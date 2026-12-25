package api_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

const (
	alice   = "isp/alice"
	goodOne = "correct horse battery"
	session = "/v1/~/session"
)

// withPerson has a person who has a password.
func withPerson(t *testing.T) *fixture {
	f := withAdmin(t)
	f.storage.Settings.PasswordRounds = 1000
	f.must(f.storage.Catalogue.CreateAccount(ctx, catalogue.Account{AccountRef: account(alice), Kind: catalogue.Person, Created: catalogue.Created{By: "test"}}))
	f.must(f.storage.ChangePassword(ctx, account(alice), goodOne, ""))
	return f
}

func (f *fixture) signIn(who, password string, options ...func(*http.Request)) response {
	f.Helper()
	return f.do("", "POST", session, []byte(`{"account":"`+who+`","password":"`+password+`"}`), append(options, header("Content-Type", "application/json"))...)
}

// with sends the cookie that a reply set, as a page of the server would.
func with(r response) func(*http.Request) {
	return func(q *http.Request) {
		for _, c := range r.Cookies() {
			q.AddCookie(c)
		}
		q.Header.Set("Origin", "http://"+q.URL.Host)
	}
}

func TestSignIn(t *testing.T) {
	f := withPerson(t)
	r := f.want("sign in", f.signIn(alice, goodOne), 201, `"method":"session"`)
	cs := r.Cookies()
	if len(cs) != 1 || cs[0].Name != "panama_session" || !cs[0].HttpOnly || cs[0].Secure || cs[0].SameSite != http.SameSiteStrictMode || cs[0].Path != "/" || cs[0].Domain != "" || cs[0].MaxAge != 0 || len(cs[0].Value) < 26 {
		t.Fatalf("the cookie is %+v", cs)
	}
	me := with(r)
	f.has("who", f.want("who", f.do("", "GET", "/v1/~", nil, me), 200, ""), `{"account":"isp/alice","method":"session","kind":"person","password_change_required":false}`)
	f.want("change something", f.do("", "POST", "/v1/isp/logs/notes", []byte(`{"text":"hello"}`), me, header("Content-Type", "application/json")), 201, alice)

	// Only pages of this server can use it.
	note := func(what string, status int, options ...func(*http.Request)) {
		t.Helper()
		f.want(what, f.do("", "POST", "/v1/isp/logs/notes", []byte(`{"text":"hello"}`), append([]func(*http.Request){me, header("Content-Type", "application/json")}, options...)...), status, "")
	}
	note("another port of this host", 403, header("Origin", "http://127.0.0.1:1"))
	note("another site", 403, header("Origin", "http://evil.example"))
	note("not from a browser", 403, func(q *http.Request) { q.Header.Del("Origin") })
	note("a browser that says so", 403, header("Sec-Fetch-Site", "same-site"))
	note("a browser that says otherwise", 201, header("Sec-Fetch-Site", "same-origin"))
	f.want("read from another port", f.do("", "GET", "/v1/~", nil, me, header("Sec-Fetch-Site", "same-site")), 403, "")
	f.want("read from an old browser", f.do("", "GET", "/v1/~", nil, me, func(q *http.Request) { q.Header.Del("Origin") }), 200, "")

	// A secret counts for more, and does not need a session.
	f.want("both", f.do(site, "GET", "/v1/~", nil, me), 200, site)
	f.want("no session to end", f.do(site, "DELETE", session, nil), 400, "")

	r2 := f.want("sign in again", f.signIn(alice, goodOne, me), 201, "")
	f.want("which ends the first", f.do("", "GET", "/v1/~", nil, me), 401, "not signed in")
	out := f.want("sign out", f.do("", "DELETE", session, nil, with(r2)), 204, "")
	if c := out.Cookies(); len(c) != 1 || c[0].Value != "" || c[0].MaxAge >= 0 {
		t.Errorf("signing out sets %+v", c)
	}
	f.want("signed out", f.do("", "GET", "/v1/~", nil, with(r2)), 401, "")
	f.want("nothing at all", f.do("", "DELETE", session, nil), 401, "")

	// It ends by itself.
	r = f.signIn(alice, goodOne)
	f.later(7 * time.Hour)
	f.want("in use", f.do("", "GET", "/v1/~", nil, with(r)), 200, "")
	f.later(7 * time.Hour)
	f.want("still in use", f.do("", "GET", "/v1/~", nil, with(r)), 200, "")
	f.later(9 * time.Hour)
	f.want("not used", f.do("", "GET", "/v1/~", nil, with(r)), 401, "")

	f.want("on record", f.do(admin, "GET", "/v1/-/audit", nil), 200, `"session.started"`)
	for _, secret := range []string{goodOne, cs[0].Value} {
		if strings.Contains(f.log.String(), secret) {
			t.Errorf("the log has %q", secret)
		}
	}
	// Browsers must not ask by themselves, but curl needs to be told.
	if h := f.do("", "GET", "/v1/~", nil, header("X-Requested-With", "x")).Header.Get("WWW-Authenticate"); h != "" {
		t.Errorf("a page is told %q", h)
	}
	if h := f.do("", "GET", "/v1/~", nil).Header.Get("WWW-Authenticate"); h == "" {
		t.Error("others are not told how to identify themselves")
	}
}

func TestSignInRefusals(t *testing.T) {
	f := withPerson(t)
	for what, c := range map[string][2]string{
		"wrong": {alice, "wrong"}, "nobody": {"isp/nobody", goodOne}, "a system": {site, goodOne}, "a secret": {admin, f.secrets[admin]}, "no such name": {"alice", goodOne}, "nothing": {"", ""},
	} {
		r := f.want(what, f.signIn(c[0], c[1]), 401, "unknown account or wrong password")
		if len(r.Cookies()) != 0 {
			t.Errorf("%s: it set a cookie", what)
		}
	}
	f.want("another site", f.signIn(alice, goodOne, header("Origin", "http://evil.example")), 403, "")
	f.want("a form", f.do("", "POST", session, []byte(`{}`)), 400, "application/json")
	f.want("an extra field", f.do("", "POST", session, []byte(`{"user":"x"}`), header("Content-Type", "application/json")), 422, "")

	// The password is no use where secrets are, and the other way round.
	f.secrets[alice] = goodOne
	f.want("password as a secret", f.do(alice, "GET", "/v1/~", nil), 401, "")

	// Sessions are for the management port only.
	r := f.want("sign in", f.signIn(alice, goodOne), 201, "")
	f.server.Close()
	f.server = httptest.NewServer(f.api.Handler(api.Transfer, api.NoCertificates))
	f.want("sign in on the transfer port", f.signIn(alice, goodOne), 404, "management port")
	f.want("session on the transfer port", f.do("", "GET", "/v1/~", nil, with(r)), 401, "say who you are")
	f.want("password on the transfer port", f.do(site, "PUT", "/v1/~/password", nil), 404, "management port")
}

func TestSignInNeedsPrivacy(t *testing.T) {
	f := withPerson(t)
	r := f.want("sign in", f.signIn(alice, goodOne), 201, "")
	h := f.api.Handler(api.Management, api.NoCertificates)
	far := func(q *http.Request) *httptest.ResponseRecorder {
		q.RemoteAddr = "192.0.2.7:1234"
		w := httptest.NewRecorder()
		h.ServeHTTP(w, q)
		return w
	}
	in := func() *http.Request {
		q := httptest.NewRequest("POST", session, strings.NewReader(`{"account":"`+alice+`","password":"`+goodOne+`"}`))
		q.Header.Set("Content-Type", "application/json")
		return q
	}
	use := func() *http.Request {
		q := httptest.NewRequest("GET", "/v1/~", nil)
		with(r)(q)
		return q
	}
	for what, w := range map[string]*httptest.ResponseRecorder{"sign in": far(in()), "session": far(use())} {
		if w.Code != 401 || !strings.Contains(w.Body.String(), "plain HTTP") {
			t.Errorf("%s from an untrusted network: %d %s", what, w.Code, w.Body)
		}
	}
	f.api.Trusted = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}
	if w := far(in()); w.Code != 201 {
		t.Errorf("from a trusted network: %d %s", w.Code, w.Body)
	}
}

func TestSignInOverHTTPS(t *testing.T) {
	s := withHTTPS(t, api.OptionalCertificates)
	s.storage.Settings.PasswordRounds = 1000
	s.must(s.storage.Catalogue.CreateAccount(ctx, catalogue.Account{AccountRef: account(alice), Kind: catalogue.Person, Created: catalogue.Created{By: "test"}}))
	s.must(s.storage.ChangePassword(ctx, account(alice), goodOne, ""))
	s.client = s.server.Client()
	r := s.want("sign in", s.signIn(alice, goodOne), 201, "")
	if c := r.Cookies(); len(c) != 1 || c[0].Name != "__Host-panama_session" || !c[0].Secure {
		t.Fatalf("the cookie is %+v", c)
	}
	origin := func(q *http.Request) { q.Header.Set("Origin", "https://"+q.URL.Host) }
	s.want("who", s.do("", "GET", "/v1/~", nil, with(r), origin), 200, alice)
	s.want("the other name", s.do("", "GET", "/v1/~", nil, func(q *http.Request) {
		q.AddCookie(&http.Cookie{Name: "panama_session", Value: r.Cookies()[0].Value})
	}), 401, "")
}

func TestTemporaryPassword(t *testing.T) {
	f := withPerson(t)
	put := func(what, body string, status int, text string, options ...func(*http.Request)) {
		t.Helper()
		f.want(what, f.do("", "PUT", "/v1/~/password", []byte(body), append(options, header("Content-Type", "application/json"))...), status, text)
	}
	old := f.signIn(alice, goodOne)
	const reset = "/v1/isp/-/accounts/alice/password"
	f.want("not by others", f.do(site, "POST", reset, nil), 403, "administrator")
	f.want("grant", f.post(admin, "/v1/isp/-/roles", `{"account":"isp/site","role":"channel_manager"}`), 201, "")
	f.want("not by a manager", f.do(site, "POST", reset, nil), 403, "administrator")
	f.want("not for a system", f.do(admin, "POST", "/v1/isp/-/accounts/site/password", nil), 409, "person")
	r := f.want("reset", f.do(admin, "POST", reset, nil), 201, `"expires":"`)
	password := strings.Split(r.text, `"`)[3]
	f.want("the old session", f.do("", "GET", "/v1/~", nil, with(old)), 401, "")
	f.want("the old password", f.signIn(alice, goodOne), 401, "")
	r = f.want("sign in", f.signIn(alice, password), 201, `"password_change_required":true`)
	f.want("who", f.do("", "GET", "/v1/~", nil, with(r)), 200, `"password_change_required":true`)
	f.want("anything else", f.do("", "GET", "/v1/-/groups", nil, with(r)), 403, "temporary")
	f.want("its own secrets", f.do("", "GET", "/v1/~/credentials", nil, with(r)), 403, "temporary")
	put("the wrong one", `{"current":"x","new":"`+goodOne+`"}`, 422, "not your password", with(r))
	put("the same", `{"current":"`+password+`","new":"`+password+`"}`, 422, "different", with(r))
	put("too short", `{"current":"`+password+`","new":"short"}`, 422, "12 characters", with(r))
	put("nobody", `{"new":"`+goodOne+`"}`, 401, "")
	put("choose", `{"current":"`+password+`","new":"`+goodOne+`"}`, 204, "", with(r))
	f.want("everything", f.do("", "GET", "/v1/-/groups", nil, with(r)), 200, "")
	r = f.do(admin, "POST", reset, nil)
	f.later(7 * 24 * time.Hour)
	f.want("too late", f.signIn(alice, strings.Split(r.text, `"`)[3]), 401, "expired")

	// With a secret there is no need for the current one.
	_, secret, err := f.storage.NewSecret(ctx, account(alice), "", "test")
	f.must(err)
	f.secrets[alice] = secret
	f.want("with a secret", f.do(alice, "PUT", "/v1/~/password", []byte(`{"new":"another good one"}`), header("Content-Type", "application/json")), 204, "")
	f.want("sign in", f.signIn(alice, "another good one"), 201, "")
	f.want("a system", f.do(site, "PUT", "/v1/~/password", []byte(`{"new":"another good one"}`), header("Content-Type", "application/json")), 409, "person")
}

func TestGuessing(t *testing.T) {
	f := withPerson(t)
	try := func(what, who, password string, status int) response {
		t.Helper()
		return f.want(what, f.signIn(who, password), status, "")
	}
	for range 5 {
		try("wrong", alice, "wrong", 401)
	}
	r := try("the right one, but too soon", alice, goodOne, 429)
	if r.Header.Get("Retry-After") != "30" {
		t.Errorf("Retry-After is %q", r.Header.Get("Retry-After"))
	}
	try("somebody else", "isp/bob", "wrong", 401)
	f.later(30 * time.Second)
	try("wrong again", alice, "wrong", 401)
	f.later(59 * time.Second)
	try("the wait gets longer", alice, goodOne, 429)
	f.later(time.Second)
	try("after waiting", alice, goodOne, 201)
	for range 4 {
		try("it starts again", alice, "wrong", 401)
	}
	in := try("right", alice, goodOne, 201)

	// Whoever finds a browser signed in can guess no faster.
	for range 5 {
		f.want("guess", f.do("", "PUT", "/v1/~/password", []byte(`{"current":"wrong","new":"another good one"}`), with(in), header("Content-Type", "application/json")), 422, "")
	}
	f.want("guess", f.do("", "PUT", "/v1/~/password", []byte(`{"current":"`+goodOne+`","new":"another good one"}`), with(in), header("Content-Type", "application/json")), 429, "")

	// One address cannot try every account either.
	f.later(2 * time.Hour)
	n := 0
	for i := range 60 {
		if f.signIn("isp/person"+string(rune('a'+i/26))+string(rune('a'+i%26)), "wrong").StatusCode == 401 {
			n++
		}
	}
	if n != 30 {
		t.Errorf("%d accounts could be tried, want 30", n)
	}
}

func TestAttention(t *testing.T) {
	f := withPerson(t)
	const path = "/v1/-/attention"
	f.has("nothing", f.do(site, "GET", path, nil), `{"items":[]}`)
	f.want("nobody", f.do("", "GET", path, nil), 401, "")
	f.want("no such group", f.do(site, "GET", path+"?group=x", nil), 404, "")
	f.send([]byte("a"), "a")
	f.later(8 * 24 * time.Hour)
	f.want("late", f.do(site, "GET", path, nil), 200, `{"kind":"late","group":"isp","channel":"logs","subscription":"archive","team":"Tests",`)
	f.want("the other group", f.do(site, "GET", path+"?group=billing", nil), 200, `"items":[]`)
	f.want("silence", f.post(admin, "/v1/isp/logs/subscriptions/archive/silence", `{"until":"2099-01-01T00:00:00Z","note":"x"}`), 200, "")
	f.want("silenced", f.do(site, "GET", path, nil), 200, `"silenced_until":"2099-01-01T00:00:00Z"`)
	f.want("end", f.post(admin, "/v1/isp/logs/subscriptions/archive/end", `{"reason":"x"}`), 200, "")
	f.want("no readers", f.do(site, "GET", path, nil), 200, `"items":[{"kind":"no_readers","group":"isp","channel":"logs"`)
}

func TestPagesAreOnTheManagementPort(t *testing.T) {
	f := withPerson(t)
	f.want("without a UI", f.do("", "GET", "/", nil), 404, "no such address")
	f.api.UI = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("page")) })
	r, err := http.Get(f.server.URL + "/")
	f.must(err)
	if text := read(t, r); r.StatusCode != 200 || text != "page" {
		t.Errorf("the UI: %d %q", r.StatusCode, text)
	}
	f.want("the API", f.do("", "GET", "/v1/~", nil), 401, "")
	f.server.Close()
	f.server = httptest.NewServer(f.api.Handler(api.Transfer, api.NoCertificates))
	f.want("on the transfer port", f.do("", "GET", "/", nil), 404, "no such address")
}

func TestSessionWithCertificatesOnly(t *testing.T) {
	s := withHTTPS(t, api.OnlyCertificates)
	s.client = s.server.Client()
	s.want("sign in", s.signIn(alice, goodOne), 401, "only client certificates")
	s.want("a cookie is no use", s.do("", "GET", "/v1/~", nil, func(q *http.Request) {
		q.AddCookie(&http.Cookie{Name: "__Host-panama_session", Value: "x"})
	}), 401, "only client certificates")
}

func TestAttentionOfAdministrators(t *testing.T) {
	f := withPerson(t)
	const path = "/v1/-/attention"
	for name, days := range map[string]int{"isp/site": 29, "billing/reader": 40} {
		f.must(f.storage.Catalogue.CreateCredential(ctx, catalogue.Credential{Account: account(name), ID: name, Title: "x",
			Certificate: &catalogue.Certificate{Pinned: []byte(name), KeyHash: [32]byte{byte(days)}, Expires: time.Now().Add(time.Duration(days) * 24 * time.Hour)}, Created: catalogue.Created{At: time.Now(), By: "x"}}))
	}
	data := []byte("damaged")
	f.send(data, "a")
	ms, err := f.storage.Catalogue.ListMessages(ctx, channelRef("isp/logs"), "", 1)
	f.must(err)
	_, err = f.storage.Catalogue.Checked(ctx, ms[0].Content, time.Now(), false)
	f.must(err)
	r := f.want("administrator", f.do(admin, "GET", path, nil), 200, `{"kind":"files_damaged","since":null,"deadline":null,"files":1,"silenced_until":null}`)
	if !strings.Contains(r.text, `"kind":"certificate_expiring","group":"isp","account":"isp/site"`) || strings.Contains(r.text, "billing/reader") {
		t.Errorf("certificates: %s", r.text)
	}
	f.want("of one group", f.do(admin, "GET", path+"?group=billing", nil), 200, `"items":[]`)
	f.want("anybody else", f.do(reader, "GET", path, nil), 200, `"items":[]`)
}

func channelRef(s string) model.ChannelRef {
	r, err := model.ParseChannelRef(s)
	if err != nil {
		panic(err)
	}
	return r
}
