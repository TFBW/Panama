package api_test

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/certs/certstest"
)

// secure is a server with HTTPS, and a client CA called corp.
type secure struct {
	*fixture
	corp *certstest.Pair
	ca   *x509.CertPool // the server's
}

func withHTTPS(t *testing.T, mode api.Certificates) *secure {
	f := withAdmin(t)
	s := &secure{fixture: f, corp: certstest.New(t, pkix.Name{CommonName: "corp"}, certstest.NewKey(t), nil, certstest.CA)}
	path := filepath.Join(t.TempDir(), "corp.crt")
	f.must(os.WriteFile(path, []byte(s.corp.PEM()), 0o600))
	files := &certs.Files{}
	f.must(files.AddAuthority("corp", path, ""))
	f.api.Authorities = files.Authorities()
	f.server.Close()
	f.server = httptest.NewUnstartedServer(f.api.Handler(api.Management, mode))
	own := certstest.New(t, pkix.Name{CommonName: "server"}, certstest.NewKey(t), nil, func(c *x509.Certificate) { c.DNSNames = []string{"panama.example"} })
	f.server.TLS = certs.TLS(func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return own.TLS(), nil }, mode != api.NoCertificates)
	f.server.StartTLS()
	s.ca = x509.NewCertPool()
	s.ca.AddCert(own.Certificate)
	return s
}

// with makes a request while presenting a certificate, if there is one, and
// otherwise does the same as do.
func (s *secure) with(c *tls.Certificate, as, method, path string, options ...func(*http.Request)) response {
	s.Helper()
	conf := &tls.Config{RootCAs: s.ca, ServerName: "panama.example"}
	if c != nil {
		// Send it whatever the server says about CAs, as curl does.
		conf.GetClientCertificate = func(*tls.CertificateRequestInfo) (*tls.Certificate, error) { return c, nil }
	}
	transport := &http.Transport{TLSClientConfig: conf}
	defer transport.CloseIdleConnections()
	s.client = &http.Client{Transport: transport}
	return s.do(as, method, path, nil, options...)
}

// sending gives a request a JSON body.
func sending(v any) func(*http.Request) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return func(r *http.Request) {
		r.Header.Set("Content-Type", "application/json")
		r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(b)), int64(len(b))
	}
}

func (s *secure) manage(path string, body map[string]string) response {
	s.Helper()
	return s.with(nil, admin, "POST", path, sending(body))
}

const credentials = "/v1/isp/-/accounts/site/credentials"

func subjectOf(cn string) pkix.Name { return pkix.Name{CommonName: cn, Organization: []string{"isp"}} }

func TestCertificates(t *testing.T) {
	f := withHTTPS(t, api.OptionalCertificates)
	issue := func(cn string, options ...certstest.Option) *certstest.Pair {
		return certstest.New(t, subjectOf(cn), certstest.NewKey(t), f.corp, options...)
	}
	mine := issue("site1")
	f.want("not registered yet", f.with(mine.TLS(), "", "GET", "/v1/~"), 401, `certificate "CN=site1,O=isp", from CA corp, is not registered`)
	made := f.want("register", f.manage(credentials, map[string]string{"type": "certificate", "title": "T", "ca": "corp", "subject": "cn=site1, o=isp"}), 201, `"subject":"CN=site1,O=isp"`)
	if strings.Contains(made.text, `"secret"`) || !strings.Contains(made.text, `"certificate_expires":null`) {
		t.Errorf("registered: %s", made.text)
	}
	f.want("who am I", f.with(mine.TLS(), "", "GET", "/v1/~"), 200, `"account":"isp/site","kind":"system","method":"certificate"`)
	f.want("renewed", f.with(issue("site1").TLS(), "", "GET", "/v1/~"), 200, `"account":"isp/site"`)
	f.want("expiry is recorded", f.with(nil, admin, "GET", credentials), 200, `"certificate_expires":"20`)

	stranger := certstest.New(t, pkix.Name{CommonName: "corp"}, certstest.NewKey(t), nil, certstest.CA)
	forged := certstest.New(t, subjectOf("site1"), certstest.NewKey(t), stranger)
	f.want("from another CA", f.with(forged.TLS(stranger), "", "GET", "/v1/~"), 401, "not from a CA that this server accepts")
	f.want("another subject", f.with(issue("site2").TLS(), "", "GET", "/v1/~"), 401, "not registered")
	f.want("expired", f.with(issue("site1", certstest.Expired).TLS(), "", "GET", "/v1/~"), 401, `certificate "CN=site1,O=isp" expired on `)
	f.want("for a server", f.with(issue("site1", certstest.For(x509.ExtKeyUsageServerAuth)).TLS(), "", "GET", "/v1/~"), 401, "clientAuth")
	f.want("none", f.with(nil, "", "GET", "/v1/~"), 401, "or a client certificate")
	f.want("a secret, with HTTPS", f.with(nil, site, "GET", "/v1/~"), 200, `"method":"basic"`)
	f.want("both", f.with(mine.TLS(), "isp/colleague", "GET", "/v1/~"), 200, `"account":"isp/colleague","kind":"system","method":"basic"`)
	f.want("a wrong secret, and a right certificate", f.with(mine.TLS(), "isp/nobody", "GET", "/v1/~"), 401, "wrong secret")

	// People will copy the subject from the message, so it must work as it is.
	awkward := certstest.New(t, pkix.Name{CommonName: `Smith, "J" \ é`}, certstest.NewKey(t), f.corp)
	told := f.with(awkward.TLS(), "", "GET", "/v1/~")
	_, copied, _ := strings.Cut(told.text, `certificate "`)
	copied, _, _ = strings.Cut(copied, `", from CA`)
	f.want("register what the message said", f.manage(credentials, map[string]string{"type": "certificate", "title": "T", "ca": "corp", "subject": copied}), 201, "")
	f.want("use it", f.with(awkward.TLS(), "", "GET", "/v1/~"), 200, "")

	// It really is this account, with its roles and no others.
	f.want("staging", f.with(mine.TLS(), "", "GET", "/v1/~/staging"), 200, nothing)
	f.want("not an administrator", f.with(mine.TLS(), "", "GET", "/v1/isp/-/accounts"), 403, "administrator")

	// By DNS name.
	named := issue("whatever", func(c *x509.Certificate) { c.DNSNames = []string{"Reader.example"} })
	f.want("register a DNS name", f.manage("/v1/billing/-/accounts/reader/credentials", map[string]string{"type": "certificate", "title": "T", "ca": "corp", "dns_name": "READER.example"}), 201, `"dns_name":"reader.example"`)
	f.want("use it", f.with(named.TLS(), "", "GET", "/v1/~"), 200, `"account":"billing/reader"`)
	both := issue("site1", func(c *x509.Certificate) { c.DNSNames = []string{"reader.example"} })
	f.want("belongs to two", f.with(both.TLS(), "", "GET", "/v1/~"), 401, "more than one account")

	// Pinned.
	key := certstest.NewKey(t)
	self := certstest.New(t, subjectOf("self"), key, nil)
	f.want("before", f.with(self.TLS(), "", "GET", "/v1/~"), 401, "not registered itself")
	pinned := f.want("pin", f.manage(credentials, map[string]string{"type": "certificate", "title": "T", "certificate": self.PEM()}), 201, "BEGIN CERTIFICATE")
	f.want("use it", f.with(self.TLS(), "", "GET", "/v1/~"), 200, `"account":"isp/site"`)
	f.want("renewed with the same key", f.with(certstest.New(t, subjectOf("self"), key, nil).TLS(), "", "GET", "/v1/~"), 200, `"account":"isp/site"`)
	f.want("same subject, another key", f.with(certstest.New(t, subjectOf("self"), certstest.NewKey(t), nil).TLS(), "", "GET", "/v1/~"), 401, "")
	f.want("expired, same key", f.with(certstest.New(t, subjectOf("self"), key, nil, certstest.Expired).TLS(), "", "GET", "/v1/~"), 401, "expired")
	f.want("pin it to somebody else", f.manage("/v1/isp/-/accounts/colleague/credentials", map[string]string{"type": "certificate", "title": "T", "certificate": self.PEM()}), 409, "already")
	var id struct{ ID string }
	f.must(json.Unmarshal([]byte(pinned.text), &id))
	f.want("revoke", f.with(nil, admin, "DELETE", credentials+"/"+id.ID), 204, nothing)
	f.want("use it", f.with(self.TLS(), "", "GET", "/v1/~"), 401, "")

	for _, c := range []struct {
		in    map[string]string
		field string
	}{
		{map[string]string{"ca": "nobody", "subject": "CN=x"}, "ca"},
		{map[string]string{"ca": "corp", "subject": "x"}, "subject"},
		{map[string]string{"ca": "corp"}, "subject"},
		{map[string]string{"subject": "CN=x"}, "ca"},
		{map[string]string{"ca": "corp", "dns_name": "*.example"}, "dns_name"},
		{map[string]string{"certificate": "x"}, "certificate"},
		{map[string]string{"certificate": self.PEM() + self.KeyPEM(t)}, "certificate"},
		{map[string]string{"certificate": self.PEM(), "ca": "corp"}, "certificate"},
	} {
		c.in["type"], c.in["title"] = "certificate", "x"
		r := f.with(nil, admin, "POST", credentials, header("Accept", "application/json"), sending(c.in))
		f.want(fmt.Sprint(c.in), r, 422, `"field":"`+c.field+`"`)
	}
	if strings.Contains(f.log.String(), "PRIVATE") || !strings.Contains(f.log.String(), "identity=certificate") {
		t.Error("the log has the wrong things in it")
	}
}

// Whoever could register a certificate that is not theirs would receive what its
// owner sends. Certificates are not secret, so anyone may have a copy.
func TestOnlyAdministratorsRegisterCertificates(t *testing.T) {
	f := withHTTPS(t, api.OptionalCertificates)
	theirs := certstest.New(t, subjectOf("payroll"), certstest.NewKey(t), f.corp)
	for _, in := range []map[string]string{
		{"type": "certificate", "title": "x", "certificate": theirs.PEM()},
		{"type": "certificate", "title": "x", "ca": "corp", "subject": "CN=payroll,O=isp"},
	} {
		f.want("for myself", f.with(nil, site, "POST", "/v1/~/credentials", sending(in)), 403, "only an administrator")
	}
	f.want("it is still nobody's", f.with(theirs.TLS(), "", "GET", "/v1/~"), 401, "")
}

func TestCertificatesOnly(t *testing.T) {
	f := withHTTPS(t, api.OnlyCertificates)
	mine := certstest.New(t, subjectOf("site1"), certstest.NewKey(t), f.corp)
	f.want("a secret", f.with(nil, site, "GET", "/v1/~"), 401, "only client certificates")
	r := f.want("a secret and a certificate", f.with(mine.TLS(), site, "GET", "/v1/~"), 401, "only client certificates")
	if r.Header.Get("WWW-Authenticate") != "" {
		t.Error("it asks for Basic authentication, and then refuses it")
	}
	f.want("neither", f.with(nil, "", "GET", "/v1/~"), 401, "only client certificates")
	f.want("a certificate", f.with(mine.TLS(), "", "GET", "/v1/~"), 401, "is not registered")
	f.want("the time", f.with(nil, "", "GET", "/v1/-/util/time"), 200, "")
}

func TestCertificatesOff(t *testing.T) {
	f := withHTTPS(t, api.NoCertificates)
	mine := certstest.New(t, subjectOf("site1"), certstest.NewKey(t), f.corp)
	f.want("a certificate", f.with(mine.TLS(), "", "GET", "/v1/~"), 401, "say who you are, with Basic authentication\n")
	f.want("a secret", f.with(nil, site, "GET", "/v1/~"), 200, "")
}

// Over plain HTTP a secret can be seen, so it matters where it comes from. With
// HTTPS it cannot, so it does not.
func TestWhereSecretsAreAccepted(t *testing.T) {
	f := newFixture(t)
	f.api.Trusted = []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	h := f.api.Handler(api.Transfer, api.OptionalCertificates)
	for _, c := range []struct {
		from  string
		https bool
		want  int
	}{
		{"127.0.0.1:9", false, 200},
		{"[::1]:9", false, 200},
		{"10.1.2.3:9", false, 200},
		{"[::ffff:10.1.2.3]:9", false, 200},
		{"192.0.2.1:9", false, 401},
		{"rubbish", false, 401},
		{"192.0.2.1:9", true, 200},
	} {
		r := httptest.NewRequest("GET", "/v1/~", nil)
		r.RemoteAddr = c.from
		r.SetBasicAuth(site, f.secrets[site])
		if c.https {
			r.TLS = &tls.ConnectionState{}
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != c.want {
			t.Errorf("from %s, HTTPS %v: %d %s, want %d", c.from, c.https, w.Code, w.Body, c.want)
		}
	}
}
