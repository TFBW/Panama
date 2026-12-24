package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

const (
	maxPending = 1000             // messages in one listing
	maxWait    = 60 * time.Second // for something to list
)

func subscription(r *http.Request) (model.SubscriptionRef, error) {
	ref := model.SubscriptionRef{
		ChannelRef:   model.ChannelRef{Group: r.PathValue("group"), Channel: r.PathValue("channel")},
		Subscription: r.PathValue("subscription"),
	}
	if err := ref.Check(); err != nil {
		return ref, fmt.Errorf("%w: %s", model.ErrNotFound, "no subscription can have that name")
	}
	return ref, nil
}

func (s *Server) listPending(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	var wait time.Duration
	if q := r.URL.Query().Get("wait"); q != "" {
		n, err := strconv.Atoi(q)
		if err != nil || n < 0 || time.Duration(n)*time.Second > maxWait {
			return &badRequest{"wait", fmt.Sprintf("wait must be a number of seconds, from 0 to %d", int(maxWait/time.Second))}
		}
		wait = time.Duration(n) * time.Second
	}
	ps, err := s.Storage.Pending(r.Context(), by, sub, maxPending, wait, s.Stopping)
	if err != nil {
		return err
	}
	type pending struct {
		Message     string `json:"message"`
		Fingerprint string `json:"fingerprint"`
		Name        string `json:"name"`
		Description string `json:"description,omitempty"`
		Publisher   string `json:"publisher"`
		Published   string `json:"published"`
	}
	var text strings.Builder
	out := []pending{} // not null when empty
	for _, p := range ps {
		fmt.Fprintf(&text, "%s\t%s\t%s\t%s\t%s\n", p.Message, p.Fingerprint, stamp(p.Published), p.Publisher, p.Name)
		out = append(out, pending{p.Message, p.Fingerprint.String(), p.Name, p.Description, p.Publisher, stamp(p.Published)})
	}
	s.reply(w, r, http.StatusOK, text.String(), out)
	return nil
}

func (s *Server) fetch(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	p, f, err := s.Storage.Fetch(r.Context(), by, sub, r.PathValue("message"))
	if err != nil {
		return err
	}
	defer f.Close()
	h := w.Header()
	// Whatever the file is, it is only ever a download. A browser that showed a
	// published web page could be made to act as if Panama had written it.
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+p.Name+`"`) // names cannot contain quotes
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+p.Fingerprint.String()+`"`)
	http.ServeContent(w, r, "", time.Time{}, f) // it takes care of ranges
	return nil
}

func (s *Server) acknowledge(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	fp, err := fingerprint(r.URL.Query().Get("fingerprint"), "fingerprint")
	if err != nil {
		return err
	}
	if err := s.Storage.Acknowledge(r.Context(), by, sub, r.PathValue("message"), fp); err != nil {
		return err
	}
	s.reply(w, r, http.StatusOK, "acknowledged\n", map[string]string{"state": "acknowledged"})
	return nil
}
