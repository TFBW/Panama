package api

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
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

type pendingJSON struct {
	Message     string `json:"message"`
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Publisher   string `json:"publisher"`
	Published   string `json:"published"`
}

func describe(p catalogue.Pending) pendingJSON {
	return pendingJSON{p.Message, p.Fingerprint.String(), p.Name, p.Description, p.Publisher, stamp(p.Published)}
}

// waitTime is how long a client is prepared to wait.
func waitTime(r *http.Request) (time.Duration, error) {
	q := r.URL.Query().Get("wait")
	if q == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(q)
	if err != nil || n < 0 || n > int(maxWait/time.Second) {
		return 0, &badRequest{"wait", fmt.Sprintf("wait must be a number of seconds, from 0 to %d", int(maxWait/time.Second))}
	}
	return time.Duration(n) * time.Second, nil
}

func (s *Server) listPending(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	wait, err := waitTime(r)
	if err != nil {
		return err
	}
	ps, err := s.Storage.Pending(r.Context(), by, sub, r.URL.Query().Get("after"), maxPending, wait, s.Stopping)
	if err != nil {
		return err
	}
	s.notice(w, r, sub.ChannelRef)
	var text strings.Builder
	out := []pendingJSON{} // not null when empty
	for _, p := range ps {
		fmt.Fprintf(&text, "%s\t%s\t%s\t%s\t%s\n", p.Message, p.Fingerprint, stamp(p.Published), p.Publisher, p.Name)
		out = append(out, describe(p))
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
	s.download(w, r, sub, p, f)
	return nil
}

func (s *Server) download(w http.ResponseWriter, r *http.Request, sub model.SubscriptionRef, p catalogue.Pending, f io.ReadSeeker) {
	sendFile(w, r, p, f)
	if l, ok := w.(*loggedWriter); ok {
		s.events().FetchedBytes.Add(float64(l.sent), sub.Group, sub.Channel, sub.Subscription)
	}
}

func sendFile(w http.ResponseWriter, r *http.Request, p catalogue.Pending, f io.ReadSeeker) {
	h := w.Header()
	// Whatever the file is, it is only ever a download. A browser that showed a
	// published web page could be made to act as if Panama had written it.
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+p.Name+`"`) // names cannot contain quotes
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "private, no-cache")
	h.Set("ETag", `"`+p.Fingerprint.String()+`"`)
	http.ServeContent(w, r, "", time.Time{}, f) // it takes care of ranges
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
		if errors.Is(err, model.ErrMismatch) {
			s.events().AckMismatches.Add(1, sub.Group, sub.Channel, sub.Subscription)
		}
		return err
	}
	s.reply(w, r, http.StatusOK, "acknowledged\n", map[string]string{"state": "acknowledged"})
	return nil
}
