package api_test

import (
	"bytes"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/certs/certstest"
)

const statedHeader = "Panama-Account"

// withStated has accounts that are believed without proof on this machine.
func withStated(t *testing.T) *fixture {
	f := withAdmin(t)
	for _, a := range []string{"render", "boss"} {
		f.want(a, f.post(admin, "/v1/isp/-/accounts", `{"name":"`+a+`","kind":"system","believed_from":["127.0.0.1"]}`), 201, `"believed_from":["127.0.0.1"]`)
	}
	return f
}

func TestStatedIdentity(t *testing.T) {
	f := withStated(t)
	var log bytes.Buffer
	f.api.Log = slog.New(slog.NewTextHandler(&log, nil))
	as := func(name string) func(*http.Request) { return header(statedHeader, name) }
	me := func(what string, status int, text string, options ...func(*http.Request)) {
		t.Helper()
		f.want(what, f.do("", "GET", "/v1/~", nil, options...), status, text)
	}
	me("render", 200, `"account":"isp/render","kind":"system","method":"stated","administrator":false`, as("isp/render"))
	f.must(f.storage.RecordSeen(ctx))
	if a, err := f.storage.Catalogue.GetAccount(ctx, account("isp/render")); err != nil || a.LastSeen.IsZero() {
		t.Errorf("it was not seen: %+v, %v", a, err)
	}
	about := `"purpose":"P","team":"T","accounts":["isp/render"]`
	f.want("publisher", f.post(admin, "/v1/isp/logs/publishers", `{"name":"farm",`+about+`}`), 201, "")
	f.want("staging", f.do("", "PUT", staging([]byte("x"))+"?name=x", []byte("x"), as("isp/render")), 201, "staged\n")
	f.want("publishing", f.do("", "POST", staging([]byte("x"))+"/publish?channel=isp/logs:farm", nil, as("isp/render")), 201, "isp/logs\t")

	// Whoever is not believed learns nothing about why, because that would help
	// somebody who is trying names. The server's log has the reason.
	refused := func(name, why string) {
		t.Helper()
		log.Reset()
		me(why, 401, "prove who you are, with a secret or a certificate: "+name+" is not believed from 127.0.0.1\n", as(name))
		if !strings.Contains(log.String(), why) || !strings.Contains(log.String(), "account="+name+" from=127.0.0.1") {
			t.Errorf("the log does not say %q: %s", why, &log)
		}
	}
	refused(site, "not believed from anywhere")
	refused("isp/nobody", "no such account")
	refused("nowhere/x", "no such account")
	f.want("a promotion", f.post(admin, "/v1/-/administrators", `{"account":"isp/boss"}`), 204, "")
	refused("isp/boss", "it is an administrator")
	f.want("disabling", f.patch(admin, "/v1/isp/-/accounts/render", `"1"`, `{"disabled":true}`), 200, "")
	refused("isp/render", "it is disabled")
	f.want("moving", f.patch(admin, "/v1/isp/-/accounts/render", `"2"`, `{"disabled":false,"believed_from":["10.1.2.3"]}`), 200, `"believed_from":["10.1.2.3"]`)
	refused("isp/render", "it is not believed from there")
	f.want("moving back", f.patch(admin, "/v1/isp/-/accounts/render", `"3"`, `{"believed_from":["10.1.2.3","127.0.0.0/8"]}`), 200, "")
	me("again", 200, "", as("isp/render"))

	me("no name", 401, "full name", as("render"))
	me("two names", 401, "full name", as("isp/render"), func(r *http.Request) { r.Header.Add(statedHeader, "isp/render") })
	me("an empty name", 401, "say who you are", as(""))

	// Proof counts for more, but must agree.
	f.want("proof", f.do(site, "GET", "/v1/~", nil, as(site)), 200, `"account":"isp/site","kind":"system","method":"basic"`)
	f.want("a conflict", f.do(site, "GET", "/v1/~", nil, as("isp/render")), 401, "belongs to isp/site")
	f.want("a wrong secret", f.do("isp/nobody", "GET", "/v1/~", nil, as("isp/render")), 401, "wrong secret")

	// It must not turn into something that lasts.
	const secrets = "/v1/~/credentials"
	f.want("a secret", f.do("", "POST", secrets, []byte(`{"type":"secret","title":"T"}`), as("isp/render"), header("Content-Type", "application/json")), 403, "prove who you are to do that")
	f.want("revoking", f.do("", "DELETE", secrets+"/x", nil, as("isp/render")), 403, "prove who you are to do that")
	f.want("looking", f.do("", "GET", secrets, nil, as("isp/render")), 200, "[]")

	f.want("a person", f.post(admin, "/v1/isp/-/accounts", `{"name":"p","kind":"person","believed_from":["::1"]}`), 422, "only a system can be believed without proof")
	f.want("nonsense", f.patch(admin, "/v1/isp/-/accounts/render", `"4"`, `{"believed_from":["10.1.2.3/8"]}`), 422, "did you mean 10.0.0.0/8?")
	f.want("not a list", f.patch(admin, "/v1/isp/-/accounts/render", `"4"`, `{"believed_from":"10.1.2.3"}`), 422, "believed_from")
	f.want("no longer", f.patch(admin, "/v1/isp/-/accounts/render", `"4"`, `{"believed_from":null}`), 200, `"believed_from":[]`)
	refused("isp/render", "not believed from anywhere")
	f.want("the history", f.do(admin, "GET", "/v1/isp/-/audit?limit=1", nil), 200, `believed from was \"10.1.2.3, 127.0.0.0/8\"`)
}

func TestWhereStatedIdentityIsBelieved(t *testing.T) {
	f := withStated(t)
	f.api.Trusted = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")} // which is about secrets, and nothing else
	f.want("places", f.patch(admin, "/v1/isp/-/accounts/render", `"1"`, `{"believed_from":["10.1.0.0/16","fd00::/8","10.7.0.1-10.7.0.9 via 10.0.0.1","2001:db8::/64 via 10.0.0.1"]}`), 200, "")
	h := f.api.Handler(api.Transfer, api.OptionalCertificates)
	try := func(from string, options ...func(*http.Request)) (int, string) {
		r := httptest.NewRequest("GET", "/v1/~", nil)
		r.RemoteAddr = from
		r.Header.Set(statedHeader, "isp/render")
		for _, o := range options {
			o(r)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	https := func(r *http.Request) { r.TLS = &tls.ConnectionState{} }
	for from, want := range map[string]int{
		"10.1.2.3:9": 200, "[::ffff:10.1.2.3]:9": 200, "[fd00::1]:9": 200, "[fd00::1%eth0]:9": 200,
		"10.2.0.1:9": 401, "127.0.0.1:9": 401, "[::1]:9": 401, "192.0.2.1:9": 401, "10.0.0.1:9": 401, "10.7.0.1:9": 401, "[2001:db8::1]:9": 401, "": 401, "rubbish": 401,
	} {
		if code, text := try(from); code != want {
			t.Errorf("from %q: %d %s, want %d", from, code, text, want)
		}
		if code, _ := try(from, https); code != want {
			t.Errorf("from %q, with HTTPS: %d, want %d", from, code, want)
		}
	}
	secret := func(r *http.Request) { r.Header.Del(statedHeader); r.SetBasicAuth(site, f.secrets[site]) }
	if code, text := try("10.1.2.3:9", secret); code != 401 || !strings.Contains(text, "plain HTTP") {
		t.Errorf("a secret, from a network that is not trusted with them: %d %s", code, text)
	}

	for _, c := range []struct {
		from  string
		lines []string // of X-Forwarded-For
		want  int
		place string
	}{
		{"10.0.0.1:9", []string{"10.7.0.1"}, 200, "10.7.0.1 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"[2001:db8::5]"}, 200, "2001:db8::5 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"[2001:db8::5]:80"}, 200, "2001:db8::5 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"10.7.0.1:80"}, 200, "10.7.0.1 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"::ffff:10.7.0.1"}, 200, "10.7.0.1 via 10.0.0.1"},
		// Only what the proxy wrote, at the end, means anything.
		{"10.0.0.1:9", []string{"10.7.0.1, 10.8.0.1"}, 401, "10.8.0.1 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"10.7.0.1", "10.8.0.1"}, 401, "10.8.0.1 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"rubbish, 10.8.0.1 , 10.7.0.9"}, 200, "10.7.0.9 via 10.0.0.1"},
		{"10.0.0.1:9", []string{"10.7.0.1, "}, 401, "unknown via 10.0.0.1"},
		{"10.0.0.1:9", []string{"10.7.0.1", ""}, 401, "unknown via 10.0.0.1"},
		{"10.0.0.1:9", []string{"unknown"}, 401, "unknown via 10.0.0.1"},
		// Another proxy, or a client that pretends to be one.
		{"10.0.0.2:9", []string{"10.7.0.1"}, 401, "10.7.0.1 via 10.0.0.2"},
		{"192.0.2.1:9", []string{"10.1.2.3"}, 401, "10.1.2.3 via 192.0.2.1"},
		// Somebody behind a machine that is believed when it speaks for itself.
		{"10.1.2.3:9", []string{"10.1.2.4"}, 401, "10.1.2.4 via 10.1.2.3"},
	} {
		forwarded := func(r *http.Request) { r.Header["X-Forwarded-For"] = c.lines }
		code, text := try(c.from, forwarded)
		if code != c.want || code == 401 && !strings.Contains(text, "isp/render is not believed from "+c.place+"\n") {
			t.Errorf("from %s for %q: %d %s, want %d and %s", c.from, c.lines, code, text, c.want, c.place)
		}
		r := httptest.NewRequest("GET", "/v1/-/util/source", nil)
		r.RemoteAddr = c.from
		forwarded(r)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != 200 || w.Body.String() != c.place+"\n" {
			t.Errorf("the source of %s for %q is %d %s, want %s", c.from, c.lines, w.Code, w.Body, c.place)
		}
	}
	for _, name := range []string{"Forwarded", "Via", "X-Real-IP"} { // which say that there is a proxy, and are not read
		if code, text := try("10.1.2.3:9", header(name, "10.1.2.3")); code != 401 || !strings.Contains(text, "from unknown via 10.1.2.3") {
			t.Errorf("with %s: %d %s", name, code, text)
		}
		if code, _ := try("10.0.0.1:9", header(name, "10.8.0.1"), header("X-Forwarded-For", "10.7.0.1")); code != 200 {
			t.Errorf("with %s as well: %d", name, code)
		}
	}
	for _, name := range []string{"Accept-Language", "Origin", "Sec-Fetch-Site"} {
		for _, value := range []string{"x", ""} { // a script can empty Accept-Language, but not remove it
			if code, text := try("10.1.2.3:9", header(name, value)); code != 401 || !strings.Contains(text, "browser") {
				t.Errorf("with %s: %q: %d %s", name, value, code, text)
			}
		}
	}
}

func TestSource(t *testing.T) {
	f := newFixture(t)
	f.want("directly", f.do("", "GET", "/v1/-/util/source", nil), 200, "127.0.0.1\n")
	asJSON := header("Accept", "application/json")
	f.want("as JSON", f.do("", "GET", "/v1/-/util/source", nil, asJSON), 200, `{"address":"127.0.0.1","proxy":null}`)
	f.want("by a proxy", f.do("", "GET", "/v1/-/util/source", nil, asJSON, header("X-Forwarded-For", "::5")), 200, `{"address":"::5","proxy":"127.0.0.1"}`)
	f.want("by a proxy that does not say", f.do("", "GET", "/v1/-/util/source", nil, asJSON, header("Via", "x")), 200, `{"address":null,"proxy":"127.0.0.1"}`)
}

func TestStatedIdentityWithCertificates(t *testing.T) {
	for _, mode := range []api.Certificates{api.OptionalCertificates, api.OnlyCertificates} {
		f := withHTTPS(t, mode)
		a, err := f.storage.Catalogue.GetAccount(ctx, account(site))
		f.must(err)
		a.BelievedFrom = []string{"127.0.0.1"}
		f.must(f.storage.Catalogue.UpdateAccount(ctx, a, catalogue.Created{By: "test"}))
		if mode == api.OnlyCertificates {
			f.want("only certificates", f.with(nil, "", "GET", "/v1/~", header(statedHeader, site)), 401, "only client certificates")
			continue
		}
		f.want("stated", f.with(nil, "", "GET", "/v1/~", header(statedHeader, site)), 200, `"method":"stated"`)
		f.want("register", f.manage(credentials, map[string]string{"type": "certificate", "title": "T", "ca": "corp", "subject": "CN=site1,O=isp"}), 201, "")
		mine := certstest.New(t, subjectOf("site1"), certstest.NewKey(t), f.corp)
		f.want("both", f.with(mine.TLS(), "", "GET", "/v1/~", header(statedHeader, site)), 200, `"method":"certificate"`)
		f.want("a conflict", f.with(mine.TLS(), "", "GET", "/v1/~", header(statedHeader, "isp/colleague")), 401, "belongs to isp/site")
	}
}
