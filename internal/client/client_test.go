package client

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TFBW/Panama/internal/certs/certstest"
)

func TestParseCurlConfig(t *testing.T) {
	for in, want := range map[string]string{ // the value of user
		CurlConfig("a/b", "panama_X"):                 "a/b:panama_X",
		"# mine\nsilent\nuser: \"a/b:c\"\ncacert = x": "a/b:c",
		"user = \"a/b:c\"\r\n":                        "a/b:c",
		"user a/b:c # really":                         "a/b:c",
		"-u a/b:c":                                    "a/b:c",
		"--user=a/b:c":                                "a/b:c",
		"user = \"a\\\"b\\\\c\"":                      `a"b\c`,
		"user = x\nuser = y":                          "y",
		"username = x":                                "",
		"":                                            "",
	} {
		got, err := parseCurlConfig(in)
		if err != nil || got["user"] != want {
			t.Errorf("%q: %q, %v; want %q", in, got["user"], err, want)
		}
	}
	for _, in := range []string{`user = "a`, "= x"} {
		if got, err := parseCurlConfig(in); err == nil {
			t.Errorf("%q gave %v", in, got)
		}
	}
}

func TestHTTPS(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	own := certstest.New(t, pkix.Name{CommonName: "server"}, certstest.NewKey(t), nil, func(c *x509.Certificate) { c.IPAddresses = []net.IP{net.IPv4(127, 0, 0, 1)} })
	mine := certstest.New(t, pkix.Name{CommonName: "me"}, certstest.NewKey(t), nil)
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		who := "nobody"
		if len(r.TLS.PeerCertificates) > 0 {
			who = r.TLS.PeerCertificates[0].Subject.CommonName
		} else if user, _, ok := r.BasicAuth(); ok {
			who = user
		}
		_, _ = io.WriteString(w, `{"who":"`+who+`"}`)
	}))
	s.TLS = &tls.Config{Certificates: []tls.Certificate{*own.TLS()}, ClientAuth: tls.RequestClientCert}
	s.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.StartTLS()
	defer s.Close()
	ca, crt, key := write("ca.crt", own.PEM()), write("me.crt", mine.PEM()), write("me.key", mine.KeyPEM(t))
	both := write("both.pem", mine.PEM()+mine.KeyPEM(t))
	for config, want := range map[string]string{
		"user = \"a/b:c\"\ncacert = " + ca:                      "a/b",
		"cert = " + crt + "\nkey = " + key + "\ncacert = " + ca: "me",
		"cert = " + both + "\ncacert = " + ca:                   "me",
		"user = \"a/b:c\"":                                      "error: certificate",
		"user = \"a/b\"\ncacert = " + ca:                        "error: group/account:secret",
		"cacert = " + ca:                                        "error: who you are",
		"cert = " + crt + "\ncacert = " + ca:                    "error: key",
		"user = \"a/b:c\"\ncacert = " + key:                     "error: no certificate",
		"user = \"a/b:c\"\ncacert = /nonexistent/x":             "error: no such file",
	} {
		var out struct{ Who string }
		c, err := New(s.URL+"/", write("curlrc", config))
		if err == nil {
			_, err = c.Do(context.Background(), "GET", "/", "", nil, &out)
		}
		if message, ok := strings.CutPrefix(want, "error: "); ok {
			if err == nil || !strings.Contains(err.Error(), message) {
				t.Errorf("%q: %v, want something about %q", config, err, message)
			}
		} else if err != nil || out.Who != want {
			t.Errorf("%q: %q, %v; want %q", config, out.Who, err, want)
		}
	}
}
