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
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/metrics"
	"github.com/TFBW/Panama/internal/model"
)

// Server handles requests.
type Server struct {
	Storage *core.Storage
	Log     *slog.Logger

	// Trusted lists the networks from which secrets are accepted over plain
	// HTTP. Requests from the machine itself are always trusted.
	Trusted []netip.Prefix

	// Authorities are the CAs whose certificates may identify clients. It may
	// be nil.
	Authorities *certs.Authorities

	// Version says which Panama this is.
	Version string

	// Configuration is what an administrator sees of the settings.
	Configuration map[string]any

	// Events counts what happens. It may be nil.
	Events *metrics.Events

	// IdleTimeout is how long a transfer may go without any progress.
	IdleTimeout time.Duration

	// Stopping is closed when the server is about to stop, so that nobody is
	// left waiting for new files.
	Stopping <-chan struct{}

	// Transfer is where clients transfer files, and Address what to call that
	// place. Without an Address, it is worked out from Transfer.
	Transfer      net.Addr
	TransferHTTPS bool
	Address       string

	// Library is what both ports serve under /help/ and /files/, to anybody. It may
	// be nil.
	Library http.Handler

	// UI is what the management port serves outside /v1/. It may be nil.
	UI http.Handler

	tries throttle
}

// Port says which operations to offer.
type Port int

const (
	Transfer   Port = iota // moving files, and what an account can do for itself
	Management             // everything
)

// Certificates says whether a port accepts them from clients.
type Certificates int

const (
	NoCertificates Certificates = iota
	OptionalCertificates
	OnlyCertificates // and no secrets
)

// caller is the account that is making a request.
type caller struct {
	catalogue.Account
	method     string // how it was identified
	mustChange bool   // it has a temporary password, and can do nothing else
}

// door is what a port lets through.
type door struct {
	port         Port
	certificates Certificates
}

// Handler returns the HTTP handler for a port. Section 9.3 of the
// specification explains why there are two.
func (s *Server) Handler(port Port, certificates Certificates) http.Handler {
	// No name begins with "~" or "-", so the paths under these four never
	// collide. ServeMux does not know that, and refuses to hold them all.
	d := door{port, certificates}
	self, server, group, channel := http.NewServeMux(), http.NewServeMux(), http.NewServeMux(), http.NewServeMux()
	on := func(mux *http.ServeMux) registrar {
		return func(pattern string, h accountHandler) {
			mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) { s.serve(w, r, d, h) })
		}
	}
	handle := func(mux *http.ServeMux, pattern string, h func(http.ResponseWriter, *http.Request, model.AccountRef) error) {
		on(mux)(pattern, func(w http.ResponseWriter, r *http.Request, by caller) error {
			return h(w, r, by.AccountRef)
		})
	}

	handle(self, "GET /v1/~/staging", s.listStaging)
	handle(self, "GET /v1/~/staging/{fingerprint}", s.uploadProgress)
	handle(self, "PUT /v1/~/staging/{fingerprint}", s.upload)
	handle(self, "DELETE /v1/~/staging/{fingerprint}", s.discard)
	handle(self, "POST /v1/~/staging/{fingerprint}/publish", s.publish)

	on(self)("GET /v1/~/subscriptions", s.mySubscriptions)

	const subscription = "/v1/{group}/{channel}/subscriptions/{subscription}"
	handle(channel, "GET "+subscription+"/messages", s.listPending)
	handle(channel, "GET "+subscription+"/messages/{message}/content", s.fetch)
	handle(channel, "POST "+subscription+"/messages/{message}/ack", s.acknowledge)

	handle(channel, "POST "+subscription+"/claim", s.claim)
	handle(channel, "GET "+subscription+"/work", s.listClaimed)
	handle(channel, "POST "+subscription+"/messages/{message}/requeue", s.requeue)
	handle(self, "GET /v1/~/work", s.listWork)
	handle(self, "GET /v1/~/work/{item}/content", s.fetchWork)
	handle(self, "DELETE /v1/~/work/{item}", s.finishWork)

	on(self)("GET /v1/~", s.whoAmI)
	anyone := limiter(func(h accountHandler) accountHandler { return h })
	s.credentials(on(self), "/v1/~/credentials", anyone, myself)
	server.HandleFunc("GET /v1/-/util/time", s.clock)
	server.HandleFunc("GET /v1/-/util/source", s.source)
	on(server)("GET /v1/-/util/version", s.version)
	on(server)("GET /v1/-/util/address", s.address)
	on(server)("GET /v1/-/util/policy", s.listPolicies)
	on(server)("GET /v1/-/util/policy/{key}", s.onePolicy)
	on(server)("GET /v1/-/util/filename", s.filename)
	on(server)("GET /v1/-/util/preview", s.preview)
	on(server)("GET /v1/-/settings", administrator(s.settings))

	if port == Management {
		self.HandleFunc("POST /v1/~/session", func(w http.ResponseWriter, r *http.Request) {
			err := error(errOnlyCertificates)
			if certificates != OnlyCertificates {
				err = s.signIn(w, r)
			}
			if err != nil {
				s.fail(w, r, err)
			}
		})
		on(self)("DELETE /v1/~/session", s.signOut)
		on(self)("PUT /v1/~/password", s.changePassword)
		on(group)("POST /v1/{group}/-/accounts/{account}/password", administrator(s.resetPassword))
		on(server)("GET /v1/-/attention", s.attention)
		register(s, s.groups(), on(server), "/v1/-/groups", on(group), "/v1/{group}/-")
		register(s, s.accounts(), on(group), "/v1/{group}/-/accounts", on(group), "/v1/{group}/-/accounts/{account}")
		register(s, s.channels(), on(group), "/v1/{group}/-/channels", on(channel), "/v1/{group}/{channel}")
		register(s, s.publishers(), on(channel), "/v1/{group}/{channel}/publishers", on(channel), "/v1/{group}/{channel}/publishers/{publisher}")
		register(s, s.subscriptions(), on(channel), "/v1/{group}/{channel}/subscriptions", on(channel), subscription)
		on(group)("GET /v1/{group}/-/accounts/{account}/roles", s.manager(s.accountRoles))
		s.credentials(on(group), "/v1/{group}/-/accounts/{account}/credentials", administrator, accountInPath)
		for _, path := range []string{"/v1/{group}/{channel}", "/v1/{group}/{channel}/publishers/{publisher}", subscription} {
			on(channel)("GET "+path+"/notes", s.listNotes)
			on(channel)("POST "+path+"/notes", s.addNote)
		}
		on(channel)("GET /v1/{group}/{channel}/impact", s.impact)
		on(channel)("GET "+subscription+"/follow-up", s.followUp)
		on(channel)("POST "+subscription+"/silence", s.manager(s.silence))
		on(channel)("POST "+subscription+"/reconfirm", s.reconfirm)
		on(group)("GET /v1/{group}/-/metrics", s.groupMetrics)
		on(channel)("GET /v1/{group}/{channel}/messages", s.listMessages)
		on(group)("GET /v1/{group}/-/roles", s.manager(s.listRoles))
		on(group)("POST /v1/{group}/-/roles", administrator(s.grantRole))
		on(group)("DELETE /v1/{group}/-/roles/{role}", administrator(s.revokeRole))
		on(group)("GET /v1/{group}/-/events", s.manager(s.followEvents))
		on(group)("GET /v1/{group}/-/audit", s.manager(s.listAudit))
		on(server)("GET /v1/-/events", administrator(s.followEvents))
		on(server)("GET /v1/-/audit", administrator(s.listAudit))
		on(server)("GET /v1/-/administrators", administrator(s.listAdministrators))
		on(server)("POST /v1/-/administrators", administrator(s.addAdministrator))
		on(server)("DELETE /v1/-/administrators/{group}/{account}", administrator(s.removeAdministrator))
		on(channel)("GET /v1/{group}/{channel}/dump", administrator(s.dumpChannel))
		on(server)("POST /v1/-/channels/restore", administrator(s.restoreChannel))
		on(channel)("GET /v1/{group}/{channel}/messages/{message}/content", administrator(s.readContent))
		on(channel)("PUT /v1/{group}/{channel}/messages/{message}/content", administrator(s.supplyContent))
		on(server)("GET /v1/-/clock", administrator(s.clockState))
		on(server)("POST /v1/-/clock/accept", administrator(s.acceptClock))
		on(channel)("GET /v1/{group}/{channel}/messages/{message}", s.getMessage)
		on(channel)("POST /v1/{group}/{channel}/messages/{message}/withdraw", s.withdraw)
		on(channel)("POST /v1/{group}/{channel}/publishers/{publisher}/end", s.manager(s.endPublisher))
		on(channel)("POST "+subscription+"/end", s.endSubscription)
	}

	// Browsers remember Basic credentials, and would send them with a request
	// that some other site had made up.
	sameOrigin := http.NewCrossOriginProtection()
	return s.logged(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if sameOrigin.Check(r) != nil {
			s.fail(w, r, errCrossOrigin)
			return
		}
		// ServeMux takes HEAD for GET. For content that would record, falsely,
		// that somebody collected it.
		if r.Method == http.MethodHead && strings.HasSuffix(r.URL.Path, "/content") {
			w.Header().Set("Allow", "GET")
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		first, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/v1/"), "/")
		second, _, _ := strings.Cut(rest, "/")
		switch {
		case s.Library != nil && (strings.HasPrefix(r.URL.Path, "/help/") || strings.HasPrefix(r.URL.Path, "/files/")):
			r.Pattern = "library"
			s.Library.ServeHTTP(w, r)
		case !strings.HasPrefix(r.URL.Path, "/v1/") && port == Management && s.UI != nil:
			r.Pattern = "ui"
			s.UI.ServeHTTP(w, r)
		case !strings.HasPrefix(r.URL.Path, "/v1/"):
			s.fail(w, r, fmt.Errorf("%w: no such address", model.ErrNotFound))
		case port == Transfer && first == "~" && (rest == "session" || rest == "password"):
			s.fail(w, r, fmt.Errorf("%w here: use the management port", model.ErrNotFound))
		case first == "~":
			self.ServeHTTP(w, r)
		case port == Transfer && (first == "-" && second != "util" || second == "-"):
			s.fail(w, r, fmt.Errorf("%w here: use the management port", model.ErrNotFound))
		case first == "-":
			server.ServeHTTP(w, r)
		case second == "-":
			group.ServeHTTP(w, r)
		default:
			channel.ServeHTTP(w, r)
		}
	}))
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request, d door, h accountHandler) {
	// If a request is refused, the server still reads what is left of a small
	// body before replying, and must not wait for it for ever. Without a body
	// there must be no deadline, or a long download would be cut short.
	if r.ContentLength != 0 && s.IdleTimeout > 0 {
		_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(s.IdleTimeout))
	}
	by, err := s.identify(r, d)
	if err == nil && by.mustChange && r.URL.Path != "/v1/~" && r.URL.Path != "/v1/~/session" && r.URL.Path != "/v1/~/password" {
		err = errMustChange
	}
	if err == nil {
		if l, ok := w.(*loggedWriter); ok {
			l.account, l.method = by.String(), by.method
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

var errOnlyCertificates = &errIdentity{"certificate_required", "this port accepts only client certificates as proof of who you are"}

// identify works out which account is making a request. A secret comes with the
// request, and a certificate only with the connection, so if there are both it
// is the secret that counts. So does a session, on the port that takes them.
func (s *Server) identify(r *http.Request, d door) (by caller, err error) {
	certificates := d.certificates
	user, secret, basic := r.BasicAuth()
	presented := certificates != NoCertificates && r.TLS != nil && len(r.TLS.PeerCertificates) > 0
	stated := strings.Join(r.Header.Values(statedHeader), ", ") // more than one makes no sense, and is refused as a name
	switch {
	case certificates == OnlyCertificates && (basic || !presented):
		return by, errOnlyCertificates
	case basic:
		by.method = "basic"
		by.Account, err = s.checkSecret(r, user, secret)
	case d.port == Management && certificates != OnlyCertificates && sessionID(r) != "":
		if !fromUI(r) {
			return by, errCrossOrigin
		}
		by, err = s.checkSession(r)
	case presented:
		by.method = "certificate"
		by.Account, err = s.checkCertificate(r)
	case stated != "":
		by.method = "stated"
		by.Account, err = s.believe(r, stated)
	case certificates == OptionalCertificates:
		err = &errIdentity{"identity_missing", "say who you are, with Basic authentication or a client certificate"}
	default:
		err = &errIdentity{"identity_missing", "say who you are, with Basic authentication"}
	}
	if err != nil {
		return caller{}, err
	}
	if stated != "" && stated != by.String() {
		return caller{}, &errIdentity{"identity_conflict", fmt.Sprintf("%s says %s, but the proof that came with it belongs to %s", statedHeader, stated, by)}
	}
	return by, nil
}

// statedHeader is how an account says who it is without proving it.
const statedHeader = "Panama-Account"

// believe returns the account that a request says it is from. Section 7.1 of the
// specification has the reasons for each refusal.
func (s *Server) believe(r *http.Request, stated string) (catalogue.Account, error) {
	unproven := func(format string, args ...any) error {
		return &errIdentity{"identity_unproven", fmt.Sprintf("%v: ", model.ErrUnproven) + fmt.Sprintf(format, args...)}
	}
	if has(r, "Accept-Language", "Origin", "Sec-Fetch-Site") {
		// A web page from anywhere can make its own name lead here, and then
		// use whatever this server believes of the machine that shows it. It
		// can empty the first of these headers, but cannot remove it.
		return catalogue.Account{}, unproven("your request came from a browser, where any web page could say the same")
	}
	ref, err := model.ParseAccountRef(stated)
	if err != nil {
		return catalogue.Account{}, &errIdentity{"identity_invalid", fmt.Sprintf("%s must be the full name of an account, such as isp-ops/site1", statedHeader)}
	}
	from := placeOf(r)
	a, err := s.Storage.Believe(r.Context(), ref, from)
	if errors.Is(err, model.ErrUnproven) {
		s.Log.Info("not believed", "account", ref, "from", from, "why", err)
		return a, unproven("%s is not believed from %s", ref, from)
	}
	return a, err
}

// placeOf returns where a request came from. A proxy adds the address of whoever it
// is acting for to the end of X-Forwarded-For. Anything before that is only what
// the client wrote there itself, so it means nothing.
//
// If a proxy leaves the header as it was, the client has written all of it. There is
// no telling, so whoever lists a proxy in a record has to know that it does not.
func placeOf(r *http.Request) model.Place {
	peer := address(r.RemoteAddr)
	if !has(r, "X-Forwarded-For", "Forwarded", "X-Real-Ip", "Via") {
		return model.Place{Client: peer}
	}
	list := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	last := strings.TrimSpace(list[len(list)-1])
	client, err := netip.ParseAddr(strings.Trim(last, "[]"))
	if err != nil {
		p, _ := netip.ParseAddrPort(last) // as some proxies have it
		client = p.Addr()
	}
	return model.Place{Client: client.Unmap().WithZone(""), Proxy: peer}
}

// has reports whether a request has any of some headers, even with nothing in them.
func has(r *http.Request, names ...string) bool {
	return slices.ContainsFunc(names, func(n string) bool { _, ok := r.Header[n]; return ok })
}

func (s *Server) checkCertificate(r *http.Request) (catalogue.Account, error) {
	p, err := s.Authorities.Judge(r.TLS.PeerCertificates, s.Storage.Now())
	if err != nil {
		return catalogue.Account{}, err
	}
	a, err := s.Storage.AuthenticateCertificate(r.Context(), p)
	switch {
	case errors.Is(err, model.ErrAmbiguousCertificate):
		return a, &errIdentity{"certificate_unknown", fmt.Sprintf("certificate \"%s\" is registered to more than one account, by its different names", p.Subject)}
	case !errors.Is(err, model.ErrUnknownCertificate):
		return a, err
	case len(p.CAs) > 0:
		return a, &errIdentity{"certificate_unknown", fmt.Sprintf("certificate \"%s\", from CA %s, is not registered to any account that can sign in", p.Subject, strings.Join(p.CAs, " and "))}
	case p.Problem != "":
		return a, &errIdentity{"certificate_unknown", fmt.Sprintf("certificate \"%s\" cannot be accepted: %s", p.Subject, p.Problem)}
	}
	return a, &errIdentity{"certificate_unknown", fmt.Sprintf("certificate \"%s\" is not from a CA that this server accepts, and is not registered itself", p.Subject)}
}

func (s *Server) checkSecret(r *http.Request, user, secret string) (catalogue.Account, error) {
	var none catalogue.Account
	if err := s.private(r); err != nil {
		return none, err
	}
	bad := &errIdentity{"identity_invalid", model.ErrBadSecret.Error()}
	ref, err := model.ParseAccountRef(user)
	if err != nil {
		return none, bad
	}
	a, err := s.Storage.Authenticate(r.Context(), ref, secret)
	if errors.Is(err, model.ErrBadSecret) {
		return none, bad
	}
	return a, err
}

// private refuses a secret or password that others on the network may have seen.
func (s *Server) private(r *http.Request) error {
	if r.TLS == nil && !s.trusts(r) {
		return &errIdentity{"insecure_connection", "secrets are not accepted over plain HTTP from your network; use HTTPS, and replace this secret, because it may have been seen"}
	}
	return nil
}

// trusts reports whether nobody but the administrators can have seen a request on its
// way: it is from a network that they listed, or from this machine. A connection from
// the address that it goes to never leaves the machine, whichever address that is.
func (s *Server) trusts(r *http.Request) bool {
	from := address(r.RemoteAddr)
	local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	return from.IsLoopback() || local != nil && from.IsValid() && from == address(local.String()) || within(s.Trusted, r.RemoteAddr)
}

// address returns the address of a client, or none if it makes no sense.
func address(remote string) netip.Addr {
	a, _ := netip.ParseAddrPort(remote)
	return a.Addr().Unmap().WithZone("")
}

func within(networks []netip.Prefix, remote string) bool {
	ip := address(remote)
	return slices.ContainsFunc(networks, func(p netip.Prefix) bool { return p.Contains(ip) })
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
	var field *model.FieldError
	var certificate *certs.Refusal
	var many *errTooMany
	switch {
	case errors.As(err, &many):
		p.Code = "too_many"
		return http.StatusTooManyRequests, p
	case errors.As(err, &identity):
		p.Code = identity.code
		return http.StatusUnauthorized, p
	case errors.As(err, &certificate):
		p.Code = certificate.Code
		return http.StatusUnauthorized, p
	case errors.As(err, &bad):
		p.Code, p.Field = "bad_request", bad.field
		return http.StatusBadRequest, p
	case errors.As(err, &offset):
		p.Code = "offset_beyond_held"
		return http.StatusConflict, p
	case errors.As(err, &field):
		// The request was understood, but part of a record is unacceptable.
		p.Code, p.Field = "invalid", field.Field
		return http.StatusUnprocessableEntity, p
	}
	for _, c := range []struct {
		err    error
		status int
		code   string
	}{
		{errLengthRequired, http.StatusLengthRequired, "length_required"},
		{errNoVersion, http.StatusPreconditionRequired, "version_required"},
		{errCrossOrigin, http.StatusForbidden, "cross_origin"},
		{errMustChange, http.StatusForbidden, "password_change_required"},
		{model.ErrNotPerson, http.StatusConflict, "not_a_person"},
		{model.ErrStale, http.StatusPreconditionFailed, "stale"},
		{model.ErrExists, http.StatusConflict, "exists"},
		{model.ErrLastAdministrator, http.StatusConflict, "last_administrator"},
		{model.ErrForbidden, http.StatusForbidden, "forbidden"},
		{core.ErrOverQuota, http.StatusRequestEntityTooLarge, "over_quota"},
		{model.ErrTooLarge, http.StatusRequestEntityTooLarge, "too_large"},
		{content.ErrNoSpace, http.StatusInsufficientStorage, "no_space"},
		{content.ErrSuperseded, http.StatusConflict, "superseded"},
		{content.ErrTooLong, http.StatusBadRequest, "wrong_length"},
		{content.ErrIncomplete, http.StatusBadRequest, "incomplete"},
		{model.ErrMismatch, http.StatusUnprocessableEntity, "mismatch"},
		{model.ErrName, http.StatusUnprocessableEntity, "name"},
		{model.ErrInvalid, http.StatusBadRequest, "invalid"},
		{model.ErrNotFound, http.StatusNotFound, "not_found"},
		{model.ErrNotPublisher, http.StatusForbidden, "not_publisher"},
		{model.ErrNotSubscriber, http.StatusForbidden, "not_subscriber"},
		{model.ErrAmbiguousPublisher, http.StatusBadRequest, "ambiguous_publisher"},
		{model.ErrPublishedDifferently, http.StatusConflict, "published_differently"},
		{model.ErrNotQueue, http.StatusConflict, "not_a_queue"},
		{model.ErrCourtesy, http.StatusConflict, "courtesy"},
		{model.ErrClaimFirst, http.StatusConflict, "claim_first"},
		{model.ErrClosed, http.StatusGone, "closed"},
		{model.ErrEnded, http.StatusConflict, "ended"},
		{model.ErrDamaged, http.StatusServiceUnavailable, "damaged"},
		{model.ErrSettled, http.StatusGone, "gone"},
		{model.ErrNotKept, http.StatusGone, "gone"},
	} {
		if errors.Is(err, c.err) {
			p.Code = c.code
			return c.status, p
		}
	}
	// Anything else is our fault. The details are for the log only.
	return http.StatusInternalServerError, problem{Code: "internal", Message: "something went wrong in the server; its log has the details"}
}

// statusGone is for the log only. Other servers use the same number.
const statusGone = 499

func (s *Server) fail(w http.ResponseWriter, r *http.Request, err error) {
	status, p := explain(err)
	if status == http.StatusInternalServerError {
		if errors.Is(err, context.Canceled) && r.Context().Err() != nil {
			// The client has gone, so there is nobody to tell. That is normal for
			// one that was waiting, and must not look like a failure in the log.
			if l, ok := w.(*loggedWriter); ok {
				l.status = statusGone
			}
			return
		}
		s.Log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	if status == http.StatusUnauthorized {
		s.events().AuthFailures.Add(1, p.Code)
	}
	if l, ok := w.(*loggedWriter); ok {
		l.why = p.Message // for whoever looks into it, when a gateway or a script hides it
	}
	var many *errTooMany
	if errors.As(err, &many) {
		w.Header().Set("Retry-After", retryAfter(many.wait))
	}
	// Given this, a browser would ask for a password in a window of its own. Our
	// pages have a better one.
	page := r.Header.Get("X-Requested-With") != ""
	if status == http.StatusUnauthorized && p.Code != "certificate_required" && !page {
		w.Header().Set("WWW-Authenticate", `Basic realm="Panama"`)
	}
	s.reply(w, r, status, p.Message+"\n", p)
}

// reply sends text, or JSON to a client that asks for it.
func (s *Server) reply(w http.ResponseWriter, r *http.Request, status int, text string, v any) {
	w.Header().Set("Vary", "Accept")
	if !strings.Contains(strings.Join(r.Header.Values("Accept"), ","), "application/json") {
		v = nil
	}
	s.send(w, status, text, v)
}

// send sends v as JSON, unless it is nil, or else text.
func (s *Server) send(w http.ResponseWriter, status int, text string, v any) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if v == nil {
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
