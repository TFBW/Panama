package certs

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/pem"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/certs/certstest"
)

func name(cn string) pkix.Name { return pkix.Name{CommonName: cn, Organization: []string{"isp-ops"}} }

func write(t *testing.T, path, text string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// tricky is a name in every way unlike those that people expect.
func tricky() pkix.Name {
	oid := func(n ...int) asn1.ObjectIdentifier { return n }
	return pkix.Name{ExtraNames: []pkix.AttributeTypeAndValue{
		{Type: oid(0, 9, 2342, 19200300, 100, 1, 25), Value: "com"},
		{Type: oid(0, 9, 2342, 19200300, 100, 1, 25), Value: "example"},
		{Type: oid(2, 5, 4, 10), Value: `Smith, Jones + "Co"; <x>\=`},
		{Type: oid(2, 5, 4, 11), Value: "#hash"},
		{Type: oid(2, 5, 4, 11), Value: " spaces "},
		{Type: oid(2, 5, 4, 3), Value: "Zoë"},
		{Type: oid(1, 2, 840, 113549, 1, 9, 1), Value: "a@example.com"},
	}}
}

func TestSubject(t *testing.T) {
	c := certstest.New(t, tricky(), certstest.NewKey(t), nil)
	want := `emailAddress=a@example.com,CN=Zoë,OU=\ spaces\ ,OU=\#hash,O=Smith\, Jones \+ \"Co\"\; \<x\>\\=,DC=example,DC=com`
	got, err := subject(c.Certificate)
	if err != nil || got != want {
		t.Errorf("subject is\n%s, %v; want\n%s", got, err, want)
	}

	// What OpenSSL shows is what people will copy, so it must mean the same.
	path := write(t, filepath.Join(t.TempDir(), "c.pem"), c.PEM())
	for _, form := range []string{"RFC2253", "RFC2253,-esc_msb", "RFC2253,space_eq"} {
		out, err := exec.Command("openssl", "x509", "-in", path, "-noout", "-subject", "-nameopt", form).Output()
		if err != nil {
			t.Skip("openssl is needed for this:", err)
		}
		text := strings.TrimSuffix(strings.TrimPrefix(string(out), "subject="), "\n")
		if parsed, err := ParseSubject(text); err != nil || parsed != want {
			t.Errorf("from openssl, %s\nbecame %s, %v", text, parsed, err)
		}
	}
}

func TestParseSubject(t *testing.T) {
	for in, want := range map[string]string{
		"CN=a,O=b":          "CN=a,O=b",
		" cn = a b , o= b ": "CN=a b,O=b",
		`CN=a\ ,O=b`:        `CN=a\ ,O=b`,
		`CN=\C3\A9`:         "CN=é",
		`CN=a\00b`:          `CN=a\00b`,
		"OU=b+CN=a,O=c":     "CN=a+OU=b,O=c",
		"E=x@y,S=NSW":       "emailAddress=x@y,ST=NSW",
		"2.5.4.3=a":         "CN=a",
		"1.2.3.4=#0C0161":   "1.2.3.4=#0c0161",
		`CN=a=b`:            "CN=a=b",
		`CN=\#x`:            `CN=\#x`,
		"":                  "",
		"site1":             "",
		"CN=":               "",
		"CN=a,":             "",
		"CN=a,,O=b":         "",
		`CN="a"`:            "",
		`CN=a\`:             "",
		`CN=a\q`:            "",
		`CN=\FF`:            "",
		"CN=#zz":            "",
		"X=a":               "",
		"1=a":               "",
		"01.2=a":            "",
		"CN=a;O=b":          "",
	} {
		got, err := ParseSubject(in)
		if got != want || (err == nil) != (want != "") {
			t.Errorf("%q became %q, %v; want %q", in, got, err, want)
		}
	}
}

func FuzzParseSubject(f *testing.F) {
	for _, s := range []string{"CN=a,O=b", `CN=\C3\A9+OU=\ x\ `, "1.2.3=#0c0161", `CN=\00`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		one, err := ParseSubject(s)
		if err != nil {
			return
		}
		if two, err := ParseSubject(one); err != nil || two != one {
			t.Errorf("%q became %q, and then %q, %v", s, one, two, err)
		}
	})
}

func TestJudge(t *testing.T) {
	now := time.Now()
	key := certstest.NewKey(t)
	corp := certstest.New(t, name("corp"), certstest.NewKey(t), nil, certstest.CA)
	other := certstest.New(t, name("corp"), certstest.NewKey(t), nil, certstest.CA) // the same name means nothing
	old := certstest.New(t, name("old"), certstest.NewKey(t), nil, certstest.CA, certstest.Expired)
	middle := certstest.New(t, name("middle"), certstest.NewKey(t), corp, certstest.CA)
	withNames := func(c *x509.Certificate) { c.DNSNames = []string{"Site1.Example.com"} }
	revoked := certstest.New(t, name("revoked"), certstest.NewKey(t), corp)
	badMiddle := certstest.New(t, name("bad"), certstest.NewKey(t), corp, certstest.CA)

	f := &Files{}
	dir := t.TempDir()
	add := func(name string, ca *certstest.Pair, crl []byte) {
		t.Helper()
		list := ""
		if crl != nil {
			list = write(t, filepath.Join(dir, name+".crl"), string(crl))
		}
		if err := f.AddAuthority(name, write(t, filepath.Join(dir, name+".crt"), ca.PEM()), list); err != nil {
			t.Fatal(err)
		}
	}
	add("corp", corp, corp.Revoke(t, revoked, badMiddle))
	add("old", old, nil)
	a := f.Authorities()
	if !a.Known("corp") || !a.Known("old") || a.Known("other") || (*Authorities)(nil).Known("corp") {
		t.Error("the wrong CAs are known")
	}

	for _, c := range []struct {
		what    string
		chain   []*certstest.Pair
		cas     string // which it is from
		refusal string // code
		message string
	}{
		{"ordinary", []*certstest.Pair{certstest.New(t, name("site1"), key, corp, withNames, certstest.For(x509.ExtKeyUsageClientAuth))}, "corp", "", ""},
		{"no stated use", []*certstest.Pair{certstest.New(t, name("site1"), key, corp)}, "corp", "", ""},
		{"any use", []*certstest.Pair{certstest.New(t, name("site1"), key, corp, certstest.For(x509.ExtKeyUsageAny))}, "corp", "", ""},
		{"through an intermediate", []*certstest.Pair{certstest.New(t, name("site1"), key, middle), middle}, "corp", "", ""},
		{"with the intermediate missing", []*certstest.Pair{certstest.New(t, name("site1"), key, middle)}, "", "", ""},
		{"from another CA", []*certstest.Pair{certstest.New(t, name("site1"), key, other), other}, "", "", ""},
		{"self-signed", []*certstest.Pair{certstest.New(t, name("site1"), key, nil)}, "", "", ""},
		{"from a CA that has expired", []*certstest.Pair{certstest.New(t, name("site1"), key, old)}, "", "", "depends on"},
		{"for a server", []*certstest.Pair{certstest.New(t, name("site1"), key, corp, certstest.For(x509.ExtKeyUsageServerAuth))}, "", "certificate_refused", "clientAuth"},
		{"self-signed, for a server", []*certstest.Pair{certstest.New(t, name("site1"), key, nil, certstest.For(x509.ExtKeyUsageServerAuth))}, "", "certificate_refused", "clientAuth"},
		{"expired", []*certstest.Pair{certstest.New(t, name("site1"), key, corp, certstest.Expired)}, "", "certificate_expired", now.AddDate(0, 0, -1).UTC().Format("2 January 2006")},
		{"not yet valid", []*certstest.Pair{certstest.New(t, name("site1"), key, corp, func(c *x509.Certificate) { c.NotBefore = now.Add(time.Hour) })}, "", "certificate_expired", "not valid until"},
		{"revoked", []*certstest.Pair{revoked}, "", "certificate_revoked", `"CN=revoked,O=isp-ops" was revoked`},
		{"through a revoked intermediate", []*certstest.Pair{certstest.New(t, name("site1"), key, badMiddle), badMiddle}, "", "certificate_revoked", "revoked"},
	} {
		var chain []*x509.Certificate
		for _, p := range c.chain {
			chain = append(chain, p.Certificate)
		}
		p, err := a.Judge(chain, now)
		var r *Refusal
		if errors.As(err, &r) != (c.refusal != "") || r != nil && (r.Code != c.refusal || !strings.Contains(r.Message, c.message)) {
			t.Errorf("%s: %v, want %s with %q", c.what, err, c.refusal, c.message)
			continue
		}
		if err != nil {
			continue
		}
		if strings.Join(p.CAs, " ") != c.cas || p.KeyHash != KeyHash(chain[0]) || p.Subject != "CN=site1,O=isp-ops" || !p.Expires.Equal(chain[0].NotAfter) || (p.Problem != "") != (c.message != "") {
			t.Errorf("%s: %+v", c.what, p)
		}
		if c.what == "ordinary" && strings.Join(p.DNSNames, " ") != "site1.example.com" {
			t.Errorf("DNS names are %v", p.DNSNames)
		}
	}
	if _, err := (*Authorities)(nil).Judge([]*x509.Certificate{certstest.New(t, name("x"), key, nil).Certificate}, now); err != nil {
		t.Errorf("without any CAs: %v", err)
	}
}

// An intermediate CA can be listed by itself, and then only what it issued is
// accepted, subject to its own list.
func TestIntermediateListed(t *testing.T) {
	root := certstest.New(t, name("root"), certstest.NewKey(t), nil, certstest.CA)
	middle := certstest.New(t, name("middle"), certstest.NewKey(t), root, certstest.CA)
	good, bad := certstest.New(t, name("good"), certstest.NewKey(t), middle), certstest.New(t, name("bad"), certstest.NewKey(t), middle)
	direct := certstest.New(t, name("direct"), certstest.NewKey(t), root)
	dir := t.TempDir()
	f := &Files{}
	if err := f.AddAuthority("m", write(t, filepath.Join(dir, "m.crt"), middle.PEM()), write(t, filepath.Join(dir, "m.crl"), string(middle.Revoke(t, bad)))); err != nil {
		t.Fatal(err)
	}
	judge := func(p ...*x509.Certificate) (string, error) {
		got, err := f.Authorities().Judge(p, time.Now())
		return strings.Join(got.CAs, " "), err
	}
	if cas, err := judge(good.Certificate); cas != "m" || err != nil {
		t.Errorf("good: %q, %v", cas, err)
	}
	if _, err := judge(bad.Certificate, middle.Certificate); err == nil {
		t.Error("a revoked certificate is accepted")
	}
	if cas, err := judge(direct.Certificate, root.Certificate); cas != "" || err != nil {
		t.Errorf("from the root: %q, %v", cas, err)
	}
}

func TestBadFiles(t *testing.T) {
	ca := certstest.New(t, name("ca"), certstest.NewKey(t), nil, certstest.CA)
	other := certstest.New(t, name("other"), certstest.NewKey(t), nil, certstest.CA)
	leaf := certstest.New(t, name("leaf"), certstest.NewKey(t), ca)
	crl := func(der []byte) string { return string(pem.EncodeToMemory(&pem.Block{Type: "X509 CRL", Bytes: der})) }
	for _, c := range []struct{ what, cert, crl, want string }{
		{"good", ca.PEM(), crl(ca.Revoke(t, leaf)), ""},
		{"text around it", "Certificate:\n  Data\n" + ca.PEM() + "\n", "", ""},
		{"two, during a change", ca.PEM() + other.PEM(), crl(ca.Revoke(t)) + crl(other.Revoke(t)), ""},
		{"DER list", ca.PEM(), string(ca.Revoke(t)), ""},
		{"nothing", "", "", "no certificate"},
		{"not a CA", leaf.PEM(), "", "not the certificate of a CA"},
		{"with a key", ca.PEM() + ca.KeyPEM(t), "", "private key"},
		{"damaged", strings.Replace(ca.PEM(), "MII", "M!I", 1), "", "not valid PEM"},
		{"cut short", ca.PEM()[:200], "", "not valid PEM"},
		{"another CA's list", ca.PEM(), crl(other.Revoke(t)), "not signed by this CA"},
		{"a certificate for a list", ca.PEM(), ca.PEM(), "expected a revocation list"},
		{"rubbish for a list", ca.PEM(), "hello", "revocation list"},
	} {
		var list []byte
		if c.crl != "" {
			list = []byte(c.crl)
		}
		_, err := newAuthority("x", []byte(c.cert), list)
		if (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want something about %q", c.what, err, c.want)
		}
	}

	now := time.Now()
	for what, c := range map[string]struct{ text, want string }{
		"good":       {leaf.PEM(), ""},
		"two":        {leaf.PEM() + ca.PEM(), "only one"},
		"with a key": {leaf.PEM() + leaf.KeyPEM(t), "private key"},
		"expired":    {certstest.New(t, name("x"), certstest.NewKey(t), nil, certstest.Expired).PEM(), "expired"},
		"a server's": {certstest.New(t, name("x"), certstest.NewKey(t), nil, certstest.For(x509.ExtKeyUsageServerAuth)).PEM(), "clientAuth"},
	} {
		if _, err := ParsePinned(c.text, now); (err == nil) != (c.want == "") || err != nil && !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v, want something about %q", what, err, c.want)
		}
	}
}

func TestRefresh(t *testing.T) {
	dir := t.TempDir()
	path := func(n string) string { return filepath.Join(dir, n) }
	one := certstest.New(t, name("one"), certstest.NewKey(t), nil)
	two := certstest.New(t, name("two"), certstest.NewKey(t), nil)
	write(t, path("s.crt"), one.PEM())
	write(t, path("s.key"), one.KeyPEM(t))
	f := &Files{}
	if err := os.Chmod(path("s.key"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddServer("the port", path("s.crt"), path("s.key")); err == nil || !strings.Contains(err.Error(), "chmod") {
		t.Errorf("a key for all to read: %v", err)
	}
	if err := os.Chmod(path("s.key"), 0o640); err != nil {
		t.Fatal(err)
	}
	get, err := f.AddServer("the port", path("s.crt"), path("s.key"))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	log := slog.New(slog.NewTextHandler(&out, nil))
	refresh := func(want *certstest.Pair, lines int, says string) {
		t.Helper()
		out.Reset()
		f.Refresh(log)
		if c, _ := get(nil); !c.Leaf.Equal(want.Certificate) {
			t.Errorf("the certificate in use is %s", c.Leaf.Subject)
		}
		if strings.Count(out.String(), "\n") != lines || !strings.Contains(out.String(), says) {
			t.Errorf("log is %q, want %d lines with %q", out.String(), lines, says)
		}
	}
	refresh(one, 0, "")
	write(t, path("s.crt"), two.PEM()) // but not yet the key
	refresh(one, 1, "stays in use")
	refresh(one, 0, "")
	write(t, path("s.key"), two.KeyPEM(t))
	refresh(two, 1, "certificate replaced")
	refresh(two, 0, "")
	if err := os.Remove(path("s.crt")); err != nil {
		t.Fatal(err)
	}
	refresh(two, 1, "no such file")
	refresh(two, 0, "")
	write(t, path("s.crt"), two.PEM())
	refresh(two, 0, "")

	// Revocation lists arrive this way too.
	ca := certstest.New(t, name("ca"), certstest.NewKey(t), nil, certstest.CA)
	client := certstest.New(t, name("client"), certstest.NewKey(t), ca)
	write(t, path("ca.crl"), string(ca.Revoke(t)))
	if err := f.AddAuthority("ca", write(t, path("ca.crt"), ca.PEM()), path("ca.crl")); err != nil {
		t.Fatal(err)
	}
	judge := func() error {
		_, err := f.Authorities().Judge([]*x509.Certificate{client.Certificate}, time.Now())
		return err
	}
	if err := judge(); err != nil {
		t.Errorf("before: %v", err)
	}
	write(t, path("ca.crl"), string(ca.Revoke(t, client)))
	refresh(two, 1, "certificate replaced")
	if err := judge(); err == nil {
		t.Error("a revoked certificate is still accepted")
	}
}

func TestWarn(t *testing.T) {
	dir := t.TempDir()
	ca := certstest.New(t, name("ca"), certstest.NewKey(t), nil, certstest.CA)
	f := &Files{}
	if err := f.AddAuthority("corp", write(t, filepath.Join(dir, "c"), ca.PEM()), write(t, filepath.Join(dir, "l"), string(ca.Revoke(t)))); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		at   time.Time
		want []string
	}{
		{time.Now(), nil},
		{time.Now().Add(2 * time.Hour), []string{"ERROR msg=\"expired: the revocation list of client CA corp"}},
		{ca.NotAfter.AddDate(0, 0, -29), []string{"WARN msg=\"expiring soon: a certificate of client CA corp", "revocation list"}},
		{ca.NotAfter.Add(time.Hour), []string{"ERROR msg=\"expired: a certificate of client CA corp", "revocation list"}},
	} {
		var out bytes.Buffer
		f.Warn(slog.New(slog.NewTextHandler(&out, nil)), c.at)
		if strings.Count(out.String(), "\n") != len(c.want) {
			t.Errorf("at %s: %s", c.at, out.String())
		}
		for _, w := range c.want {
			if !strings.Contains(out.String(), w) {
				t.Errorf("at %s: %s; want %q", c.at, out.String(), w)
			}
		}
	}
}
