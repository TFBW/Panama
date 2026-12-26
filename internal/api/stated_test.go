package api_test

import (
	"crypto/tls"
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

// withStated has a render farm: accounts that need not prove who they are, and a
// server that believes the machine it runs on.
func withStated(t *testing.T) *fixture {
	f := withAdmin(t)
	f.api.Believed = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	for _, a := range []string{"render", "boss"} {
		f.want(a, f.post(admin, "/v1/isp/-/accounts", `{"name":"`+a+`","kind":"system","stated_identity":true}`), 201, `"stated_identity":true`)
	}
	return f
}

func TestStatedIdentity(t *testing.T) {
	f := withStated(t)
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

	// Whoever has to prove it.
	me("an account that does not allow it", 401, "record of isp/site does not allow anything else", as(site))
	me("nobody", 401, "there is no account isp/x", as("isp/x"))
	me("no name", 401, "full name", as("render"))
	me("two names", 401, "full name", as("isp/render"), func(r *http.Request) { r.Header.Add(statedHeader, "isp/render") })
	me("an empty name", 401, "say who you are", as(""))
	f.want("a promotion", f.post(admin, "/v1/-/administrators", `{"account":"isp/boss"}`), 204, "")
	me("an administrator", 401, "isp/boss is an administrator", as("isp/boss"))
	f.want("disabling", f.patch(admin, "/v1/isp/-/accounts/render", `"1"`, `{"disabled":true}`), 200, "")
	me("a disabled account", 401, "there is no account isp/render that can sign in", as("isp/render"))
	f.want("enabling", f.patch(admin, "/v1/isp/-/accounts/render", `"2"`, `{"disabled":false}`), 200, "")

	// Proof counts for more, but must agree.
	f.want("proof", f.do(site, "GET", "/v1/~", nil, as(site)), 200, `"account":"isp/site","kind":"system","method":"basic"`)
	f.want("a conflict", f.do(site, "GET", "/v1/~", nil, as("isp/render")), 401, "belongs to isp/site")
	f.want("a wrong secret", f.do("isp/nobody", "GET", "/v1/~", nil, as("isp/render")), 401, "wrong secret")

	// It must not turn into something that lasts.
	const secrets = "/v1/~/credentials"
	f.want("a secret", f.do("", "POST", secrets, []byte(`{"type":"secret","title":"T"}`), as("isp/render"), header("Content-Type", "application/json")), 403, "prove who you are to do that")
	f.want("revoking", f.do("", "DELETE", secrets+"/x", nil, as("isp/render")), 403, "prove who you are to do that")
	f.want("looking", f.do("", "GET", secrets, nil, as("isp/render")), 200, "[]")

	f.want("a person", f.post(admin, "/v1/isp/-/accounts", `{"name":"p","kind":"person","stated_identity":true}`), 422, "only a system can say who it is without proof")
	f.want("becoming a person", f.patch(admin, "/v1/isp/-/accounts/render", `"3"`, `{"kind":"person"}`), 422, "only a system can say who it is without proof")
	f.want("no longer", f.patch(admin, "/v1/isp/-/accounts/render", `"3"`, `{"stated_identity":false}`), 200, `"stated_identity":false`)
	me("no longer", 401, "does not allow anything else", as("isp/render"))
	f.want("the history", f.do(admin, "GET", "/v1/isp/-/audit?limit=1", nil), 200, `stated identity was \"true\"`)
}

func TestWhereStatedIdentityIsBelieved(t *testing.T) {
	f := withStated(t)
	f.api.Trusted = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")} // which is about secrets, and nothing else
	try := func(from string, options ...func(*http.Request)) (int, string) {
		r := httptest.NewRequest("GET", "/v1/~", nil)
		r.RemoteAddr = from
		r.Header.Set(statedHeader, "isp/render")
		for _, o := range options {
			o(r)
		}
		w := httptest.NewRecorder()
		f.api.Handler(api.Transfer, api.OptionalCertificates).ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	https := func(r *http.Request) { r.TLS = &tls.ConnectionState{} }

	f.api.Believed = nil
	if code, text := try("127.0.0.1:9"); code != 401 || !strings.Contains(text, "from your network") {
		t.Errorf("this machine, without being listed: %d %s", code, text)
	}
	f.api.Believed = []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("fd00::/8")}
	for from, want := range map[string]int{
		"10.1.2.3:9": 200, "[::ffff:10.1.2.3]:9": 200, "[fd00::1]:9": 200, "[fd00::1%eth0]:9": 200,
		"10.2.0.1:9": 401, "127.0.0.1:9": 401, "[::1]:9": 401, "192.0.2.1:9": 401, "[2001:db8::1]:9": 401, "": 401, "rubbish": 401,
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
	for name, why := range map[string]string{
		"X-Forwarded-For": "proxy", "Forwarded": "proxy", "Via": "proxy", "X-Real-IP": "proxy",
		"Accept-Language": "browser", "Origin": "browser", "Sec-Fetch-Site": "browser",
	} {
		for _, value := range []string{"x", ""} { // a script can empty Accept-Language, but not remove it
			if code, text := try("10.1.2.3:9", header(name, value)); code != 401 || !strings.Contains(text, why) {
				t.Errorf("with %s: %q: %d %s", name, value, code, text)
			}
		}
	}
}

func TestStatedIdentityWithCertificates(t *testing.T) {
	for _, mode := range []api.Certificates{api.OptionalCertificates, api.OnlyCertificates} {
		f := withHTTPS(t, mode)
		f.api.Believed = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
		a, err := f.storage.Catalogue.GetAccount(ctx, account(site))
		f.must(err)
		a.StatedIdentity = true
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
