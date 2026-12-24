// Package api serves Panama's HTTP interface. It translates between HTTP and
// the core, and makes no decisions of its own. See section 6 of the
// specification, and api/openapi.yaml.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// Server handles requests.
type Server struct {
	Storage *core.Storage
	Log     *slog.Logger

	// Trusted lists the networks from which secrets are accepted over plain
	// HTTP. Requests from the machine itself are always trusted.
	Trusted []netip.Prefix

	// IdleTimeout is how long a transfer may go without any progress.
	IdleTimeout time.Duration

	// Stopping is closed when the server is about to stop, so that nobody is
	// left waiting for new files.
	Stopping <-chan struct{}
}

// handler answers a request from a known account. An error it returns is
// reported to the client.
type handler func(w http.ResponseWriter, r *http.Request, by model.AccountRef) error

// Handler returns the server's HTTP handler.
func (s *Server) Handler() http.Handler {
	// No name begins with "~" or "-", so these paths cannot collide with those
	// of a group or channel. ServeMux does not know that, and refuses to hold
	// both, so they have one each.
	self, channel := http.NewServeMux(), http.NewServeMux()
	handle := func(mux *http.ServeMux, pattern string, h handler) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, h) })
	}

	handle(self, "GET /v1/~/staging", s.listStaging)
	handle(self, "GET /v1/~/staging/{fingerprint}", s.uploadProgress)
	handle(self, "PUT /v1/~/staging/{fingerprint}", s.upload)
	handle(self, "DELETE /v1/~/staging/{fingerprint}", s.discard)
	handle(self, "POST /v1/~/staging/{fingerprint}/publish", s.publish)

	const subscription = "/v1/{group}/{channel}/subscriptions/{subscription}"
	handle(channel, "GET "+subscription+"/messages", s.listPending)
	handle(channel, "GET "+subscription+"/messages/{message}/content", s.fetch)
	handle(channel, "POST "+subscription+"/messages/{message}/ack", s.acknowledge)

	return s.logged(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		first, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/"), "/")
		second, _, _ := strings.Cut(rest, "/")
		switch {
		case !strings.HasPrefix(r.URL.Path, "/v1/"), first == "-", second == "-":
			s.fail(w, r, fmt.Errorf("%w: no such address", model.ErrNotFound))
		case first == "~":
			self.ServeHTTP(w, r)
		default:
			channel.ServeHTTP(w, r)
		}
	}))
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, h handler) {
	// If a request is refused, the server still reads what is left of a small
	// body before replying, and must not wait for it for ever. Without a body
	// there must be no deadline, or a long download would be cut short.
	if r.ContentLength != 0 && s.IdleTimeout > 0 {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.IdleTimeout))
	}
	by, err := s.identify(r)
	if err == nil {
		if l, ok := w.(*loggedWriter); ok {
			l.account = by.String()
		}
		err = h(w, r, by)
	}
	if err != nil {
		s.fail(w, r, err)
	}
}

// errIdentity is a failure to say who is calling.
type errIdentity struct{ code, message string }

func (e *errIdentity) Error() string { return e.message }

// identify works out which account is making a request.
func (s *Server) identify(r *http.Request) (model.AccountRef, error) {
	var none model.AccountRef
	user, secret, ok := r.BasicAuth()
	if !ok {
		return none, &errIdentity{"identity_missing", "say who you are, with Basic authentication"}
	}
	if r.TLS == nil && !s.trusts(r.RemoteAddr) {
		return none, &errIdentity{"insecure_connection", "secrets are not accepted over plain HTTP from your network; use HTTPS, and replace this secret, because it may have been seen"}
	}
	bad := &errIdentity{"identity_invalid", model.ErrBadSecret.Error()}
	by, err := model.ParseAccountRef(user)
	if err != nil {
		return none, bad
	}
	if _, err := s.Storage.Authenticate(r.Context(), by, secret); errors.Is(err, model.ErrBadSecret) {
		return none, bad
	} else if err != nil {
		return none, err
	}
	return by, nil
}

func (s *Server) trusts(remote string) bool {
	addr, err := netip.ParseAddrPort(remote)
	if err != nil {
		return false
	}
	ip := addr.Addr().Unmap().WithZone("")
	for _, p := range s.Trusted {
		if p.Contains(ip) {
			return true
		}
	}
	return ip.IsLoopback()
}

// badRequest is a request that makes no sense, whatever the state of things.
type badRequest struct{ field, message string }

func (e *badRequest) Error() string { return e.message }

type problem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Field   string `json:"field,omitempty"`
}

var errLengthRequired = errors.New("Content-Length is required")

// explain turns an error into a status and a description of the problem.
func explain(err error) (int, problem) {
	p := problem{Message: err.Error()}
	var identity *errIdentity
	var bad *badRequest
	var offset *content.OffsetError
	switch {
	case errors.As(err, &identity):
		p.Code = identity.code
		return http.StatusUnauthorized, p
	case errors.As(err, &bad):
		p.Code, p.Field = "bad_request", bad.field
		return http.StatusBadRequest, p
	case errors.As(err, &offset):
		p.Code = "offset_beyond_held"
		return http.StatusConflict, p
	}
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{errLengthRequired, http.StatusLengthRequired, "length_required"},
		{core.ErrTooLarge, http.StatusRequestEntityTooLarge, "too_large"},
		{content.ErrNoSpace, http.StatusInsufficientStorage, "no_space"},
		{content.ErrSuperseded, http.StatusConflict, "superseded"},
		{content.ErrTooLong, http.StatusBadRequest, "wrong_length"},
		{content.ErrIncomplete, http.StatusBadRequest, "incomplete"},
		{model.ErrMismatch, http.StatusUnprocessableEntity, "mismatch"},
		{model.ErrInvalid, http.StatusBadRequest, "invalid"},
		{model.ErrNotFound, http.StatusNotFound, "not_found"},
		{model.ErrNotPublisher, http.StatusForbidden, "not_publisher"},
		{model.ErrNotSubscriber, http.StatusForbidden, "not_subscriber"},
		{model.ErrAmbiguousPublisher, http.StatusBadRequest, "ambiguous_publisher"},
		{model.ErrPublishedDifferently, http.StatusConflict, "published_differently"},
		{model.ErrSettled, http.StatusGone, "gone"},
	} {
		if errors.Is(err, c.err) {
			p.Code = c.code
			return c.status, p
		}
	}
	// Anything else is our fault. The details are for the log only.
	return http.StatusInternalServerError, problem{Code: "internal", Message: "something went wrong in the server; its log has the details"}
}

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, p := explain(err)
	if status == http.StatusInternalServerError && !errors.Is(err, context.Canceled) {
		s.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", `Basic realm="Panama"`)
	}
	s.reply(w, r, status, p.Message+"\n", p)
}

// reply sends text, or JSON to a client that asks for it.
func (s *Server) reply(w http.ResponseWriter, r *http.Request, status int, text string, v any) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Vary", "Accept")
	if !strings.Contains(strings.Join(r.Header.Values("Accept"), ","), "application/json") {
		h.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		fmt.Fprint(w, text)
		return
	}
	h.Set("Content-Type", "application/json")
	w.WriteHeader(status)
	e := json.NewEncoder(w)
	e.SetEscapeHTML(false)
	_ = e.Encode(v) // it can fail only if the client has gone
}

// stamp gives times in one form everywhere.
func stamp(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05Z") }
