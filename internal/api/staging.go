package api

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

type stagedJSON struct {
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name,omitempty"`
	Held        int64  `json:"held"`
	State       string `json:"state"`
	Updated     string `json:"updated"`
	Expires     string `json:"expires"`
}

func (s *Server) listStaging(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	files, err := s.Storage.Staging(r.Context(), by)
	if err != nil {
		return err
	}
	var text strings.Builder
	items := []stagedJSON{} // not null when empty
	for _, f := range files {
		fmt.Fprintf(&text, "%s\t%d\t%s\t%s\t%s\n", f.Fingerprint, f.Held, f.State, stamp(f.Updated), f.Name)
		items = append(items, stagedJSON{f.Fingerprint.String(), f.Name, f.Held, string(f.State), stamp(f.Updated), stamp(f.Expires)})
	}
	s.reply(w, r, http.StatusOK, text.String(), map[string]any{"items": items, "next": nil})
	return nil
}

func fingerprint(s, field string) (model.Fingerprint, error) {
	fp, err := model.ParseFingerprint(s)
	if err != nil {
		return fp, &badRequest{field, err.Error()}
	}
	return fp, nil
}

func (s *Server) uploadProgress(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	fp, err := fingerprint(r.PathValue("fingerprint"), "fingerprint")
	if err != nil {
		return err
	}
	held, err := s.Storage.Held(r.Context(), by, fp)
	if err != nil {
		return err
	}
	s.reply(w, r, http.StatusOK, fmt.Sprintln(held), map[string]int64{"held": held})
	return nil
}

func (s *Server) upload(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	fp, err := fingerprint(r.PathValue("fingerprint"), "fingerprint")
	if err != nil {
		return err
	}
	name := r.URL.Query().Get("name")

	// Everything that can be decided without the content is decided now. A
	// client that waits for permission, as curl does with anything large, is
	// not given it until the first read of the body.
	staged, err := s.Storage.Accept(r.Context(), by, fp, name)
	if err != nil {
		return err
	}
	if staged {
		s.reply(w, r, http.StatusOK, "already held\n", stagedNow(fp, name, fp.Length, core.Staged))
		return nil
	}
	if asking, err := isAsking(r, fp); err != nil {
		return err
	} else if asking {
		held, err := s.Storage.Held(r.Context(), by, fp)
		if err != nil {
			return err
		}
		s.reply(w, r, http.StatusOK, fmt.Sprintln(held), stagedNow(fp, name, held, core.Partial))
		return nil
	}
	offset, err := s.offset(r, by, fp)
	if err != nil {
		return err
	}
	if _, err := s.Storage.Upload(r.Context(), by, fp, name, offset, &body{r, http.NewResponseController(w), s.IdleTimeout}); err != nil {
		return err
	}
	s.reply(w, r, http.StatusCreated, "staged\n", stagedNow(fp, name, fp.Length, core.Staged))
	return nil
}

// isAsking reports whether a request only asks if a file may be sent, and from
// where. That is for clients that cannot wait for permission: some browsers, when
// refused while they are still sending, say only that the connection was lost.
func isAsking(r *http.Request, fp model.Fingerprint) (bool, error) {
	total, ok := strings.CutPrefix(r.Header.Get("Content-Range"), "bytes */")
	if !ok {
		return false, nil
	}
	if total != strconv.FormatInt(fp.Length, 10) || r.ContentLength != 0 {
		return false, &badRequest{"Content-Range", fmt.Sprintf("to ask whether a file may be sent, send Content-Range: bytes */%d, and no content", fp.Length)}
	}
	return true, nil
}

func stagedNow(fp model.Fingerprint, name string, held int64, state core.State) any {
	return struct {
		Fingerprint string `json:"fingerprint"`
		Name        string `json:"name,omitempty"`
		Held        int64  `json:"held"`
		State       string `json:"state"`
	}{fp.String(), name, held, string(state)}
}

var contentRange = regexp.MustCompile(`^bytes (\d{1,18})-(\d{1,18})/(\d{1,18})$`)

// offset works out where in the file the content of a request belongs, and
// checks that it reaches the end.
func (s *Server) offset(r *http.Request, by model.AccountRef, fp model.Fingerprint) (int64, error) {
	if r.ContentLength < 0 {
		return 0, errLengthRequired
	}
	if h := r.Header.Get("Content-Range"); h != "" {
		m := contentRange.FindStringSubmatch(h)
		if m == nil {
			return 0, &badRequest{"Content-Range", "Content-Range is not in the form bytes {first}-{last}/{length}"}
		}
		first, _ := strconv.ParseInt(m[1], 10, 64) // the pattern allows only what fits
		last, _ := strconv.ParseInt(m[2], 10, 64)
		total, _ := strconv.ParseInt(m[3], 10, 64)
		if total != fp.Length || last != fp.Length-1 || r.ContentLength != fp.Length-first {
			return 0, &badRequest{"Content-Range", fmt.Sprintf("Content-Range and Content-Length must cover the rest of the file, to byte %d", fp.Length-1)}
		}
		return first, nil
	}
	if r.ContentLength == fp.Length {
		return 0, nil
	}
	// A client told that all its content is held sends none, whatever the
	// reason. The file may have arrived whole and been interrupted before it
	// could be checked, so there may be work still to do.
	if r.ContentLength == 0 {
		if held, err := s.Storage.Held(r.Context(), by, fp); err != nil {
			return 0, err
		} else if held == fp.Length {
			return held, nil
		}
	}
	return 0, &badRequest{"Content-Length", fmt.Sprintf("Content-Length is %d, but the fingerprint says the file has %d bytes", r.ContentLength, fp.Length)}
}

func (s *Server) discard(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	fp, err := fingerprint(r.PathValue("fingerprint"), "fingerprint")
	if err != nil {
		return err
	}
	if err := s.Storage.Discard(r.Context(), by, fp); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

const maxDescription = 1000 // characters

func (s *Server) publish(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	fp, err := fingerprint(r.PathValue("fingerprint"), "fingerprint")
	if err != nil {
		return err
	}
	q := r.URL.Query()
	var targets []catalogue.Target
	for _, c := range q["channel"] {
		t, err := parseTarget(c)
		if err != nil {
			return err
		}
		targets = append(targets, t)
	}
	if len(targets) == 0 {
		return &badRequest{"channel", "say which channel to publish to, with channel={group}/{channel}"}
	}
	description, err := io.ReadAll(io.LimitReader(&body{r, http.NewResponseController(w), s.IdleTimeout}, maxDescription*utf8.UTFMax+1))
	if err != nil {
		return &badRequest{"", "the description did not arrive"}
	}
	if !utf8.Valid(description) && len(description) <= maxDescription*utf8.UTFMax {
		return &badRequest{"", "the description is not UTF-8 text"}
	} else if utf8.RuneCount(description) > maxDescription {
		return &badRequest{"", fmt.Sprintf("the description is longer than %d characters", maxDescription)}
	}

	p, err := s.Storage.Publish(r.Context(), by, fp, targets, q.Get("name"), string(description))
	if err != nil {
		return err
	}
	var text strings.Builder
	type published struct {
		Channel string `json:"channel"`
		Message string `json:"message"`
		Name    string `json:"name"`
	}
	var out []published
	for _, m := range p.Messages {
		fmt.Fprintf(&text, "%s\t%s\t%s\n", m.Channel, m.Message, m.Name)
		out = append(out, published{m.Channel.String(), m.Message, m.Name})
	}
	for _, m := range p.Messages {
		s.notice(w, r, m.Channel)
	}
	status := http.StatusCreated
	if p.Repeated {
		status = http.StatusOK
	}
	s.reply(w, r, status, text.String(), out)
	return nil
}

// parseTarget parses {group}/{channel} or {group}/{channel}:{publisher}.
func parseTarget(s string) (catalogue.Target, error) {
	name, publisher, named := strings.Cut(s, ":")
	group, channel, ok := strings.Cut(name, "/")
	t := catalogue.Target{Channel: model.ChannelRef{Group: group, Channel: channel}, Publisher: publisher}
	if !ok || t.Channel.Check() != nil || named && model.CheckName(publisher) != nil {
		return t, &badRequest{"channel", fmt.Sprintf("%q is not in the form {group}/{channel} or {group}/{channel}:{publisher}", s)}
	}
	return t, nil
}
