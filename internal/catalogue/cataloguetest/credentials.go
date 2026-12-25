package cataloguetest

import (
	"bytes"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func certificates(t *testing.T, c catalogue.Catalogue) {
	add := func(a model.AccountRef, id string, k catalogue.Certificate) error {
		return c.CreateCredential(ctx, catalogue.Credential{Account: a, ID: id, Title: "T", Certificate: &k, Created: by})
	}
	key := func(n byte) [32]byte { return [32]byte{n} }
	expires := now.AddDate(1, 0, 0)
	want(t, "pinned", add(site1, "p", catalogue.Certificate{Pinned: []byte("DER"), KeyHash: key(1), Expires: expires}), nil)
	want(t, "subject", add(site1, "s", catalogue.Certificate{CA: "corp", Subject: "CN=a"}), nil)
	want(t, "DNS name", add(site2, "d", catalogue.Certificate{CA: "corp", DNSName: "b.example"}), nil)
	want(t, "same subject, another CA", add(loader, "o", catalogue.Certificate{CA: "other", Subject: "CN=a"}), nil)
	want(t, "a secret too", c.CreateCredential(ctx, catalogue.Credential{Account: site1, ID: "x", Title: "T", Created: catalogue.Created{At: now.Add(time.Second), By: "x"}}), nil)

	want(t, "same key", add(site2, "1", catalogue.Certificate{Pinned: []byte("other"), KeyHash: key(1)}), model.ErrExists)
	want(t, "same subject", add(site2, "2", catalogue.Certificate{CA: "corp", Subject: "CN=a"}), model.ErrExists)
	want(t, "same DNS name", add(site2, "3", catalogue.Certificate{CA: "corp", DNSName: "b.example"}), model.ErrExists)
	for _, bad := range []catalogue.Certificate{{}, {CA: "corp"}, {Subject: "CN=a"}, {CA: "corp", Subject: "CN=x", DNSName: "x"}, {Pinned: []byte("x"), CA: "corp"}} {
		want(t, "makes no sense", add(site2, "4", bad), model.ErrInvalid)
	}
	want(t, "no such account", add(account("isp/x"), "5", catalogue.Certificate{CA: "corp", Subject: "CN=x"}), model.ErrNotFound)

	ks, err := c.ListCredentials(ctx, site1)
	if err != nil || len(ks) != 3 {
		t.Fatalf("credentials are %+v, %v", ks, err)
	}
	if k := ks[0].Certificate; ks[0].ID != "p" || k == nil || !bytes.Equal(k.Pinned, []byte("DER")) || k.KeyHash != key(1) || !k.Expires.Equal(expires) || k.CA+k.Subject+k.DNSName != "" {
		t.Errorf("pinned: %+v, %+v", ks[0], k)
	}
	if k := ks[1].Certificate; ks[1].ID != "s" || k == nil || k.Pinned != nil || k.CA != "corp" || k.Subject != "CN=a" || !k.Expires.IsZero() {
		t.Errorf("by subject: %+v, %+v", ks[1], k)
	}
	if ks[2].ID != "x" || ks[2].Certificate != nil {
		t.Errorf("secret: %+v", ks[2])
	}

	try := func(what string, p catalogue.Presented, who model.AccountRef, wanted error) {
		t.Helper()
		p.At, p.Expires = now, expires
		a, _, err := c.AuthenticateCertificate(ctx, p)
		want(t, what, err, wanted)
		if a.AccountRef != who {
			t.Errorf("%s: it belongs to %s, want %s", what, a.AccountRef, who)
		}
	}
	none := model.AccountRef{}
	corp := []string{"corp"}
	try("pinned", catalogue.Presented{KeyHash: key(1)}, site1, nil)
	try("subject", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=a"}, site1, nil)
	try("DNS name", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=z", DNSNames: []string{"z", "b.example"}}, site2, nil)
	try("another CA", catalogue.Presented{KeyHash: key(9), CAs: []string{"other"}, Subject: "CN=a"}, loader, nil)
	try("subject without a CA", catalogue.Presented{KeyHash: key(9), Subject: "CN=a", DNSNames: []string{"b.example"}}, none, model.ErrUnknownCertificate)
	try("wrong CA", catalogue.Presented{KeyHash: key(9), CAs: []string{"third"}, Subject: "CN=a"}, none, model.ErrUnknownCertificate)
	try("unknown", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=z"}, none, model.ErrUnknownCertificate)
	try("nothing much", catalogue.Presented{KeyHash: key(9), CAs: corp, DNSNames: []string{""}}, none, model.ErrUnknownCertificate)
	try("two accounts", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=a", DNSNames: []string{"b.example"}}, none, model.ErrAmbiguousCertificate)
	try("two CAs", catalogue.Presented{KeyHash: key(9), CAs: []string{"corp", "other"}, Subject: "CN=a"}, none, model.ErrAmbiguousCertificate)
	try("pinned, with a subject that is another's", catalogue.Presented{KeyHash: key(1), CAs: []string{"other"}, Subject: "CN=a"}, site1, nil)

	// A certificate is not a secret, nor a secret a certificate.
	want(t, "no hash", authenticate(c, site2, [32]byte{}), model.ErrBadSecret)
	want(t, "the key's hash", authenticate(c, site1, key(1)), model.ErrBadSecret)

	want(t, "revoke somebody else's", c.RevokeCredential(ctx, site2, "s", by), model.ErrNotFound)
	want(t, "revoke", c.RevokeCredential(ctx, site1, "s", by), nil)
	try("revoked", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=a"}, none, model.ErrUnknownCertificate)
	want(t, "register it to somebody else", add(site2, "2", catalogue.Certificate{CA: "corp", Subject: "CN=a"}), nil)
	try("now somebody else's", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=a"}, site2, nil)
	try("both names, one account", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=a", DNSNames: []string{"b.example"}}, site2, nil)

	a, err := c.GetAccount(ctx, site2)
	want(t, "get", err, nil)
	a.Disabled = true
	want(t, "disable", c.UpdateAccount(ctx, a, by), nil)
	try("disabled", catalogue.Presented{KeyHash: key(9), CAs: corp, Subject: "CN=a"}, none, model.ErrUnknownCertificate)
}

// The expiry date is that of the latest certificate, but machines that take
// turns with different ones must not cause a write each time.
func certificateNews(t *testing.T, c catalogue.Catalogue) {
	want(t, "add", c.CreateCredential(ctx, catalogue.Credential{Account: site1, ID: "s", Title: "T", Certificate: &catalogue.Certificate{CA: "corp", Subject: "CN=a"}, Created: by}), nil)
	show := func(at time.Duration, expires, recorded time.Time) {
		t.Helper()
		_, _, err := c.AuthenticateCertificate(ctx, catalogue.Presented{CAs: []string{"corp"}, Subject: "CN=a", Expires: expires, At: now.Add(at)})
		want(t, "present", err, nil)
		if ks, err := c.ListCredentials(ctx, site1); err != nil || !ks[0].Certificate.Expires.Equal(recorded) {
			t.Errorf("after %s: %v, %v; want %s", at, ks[0].Certificate.Expires, err, recorded)
		}
	}
	old, renewed := now.AddDate(0, 1, 0), now.AddDate(1, 0, 0)
	show(0, old, old)
	show(time.Minute, renewed, old)
	show(catalogue.CertificateNews, renewed, renewed)
	show(catalogue.CertificateNews+time.Minute, old, renewed)
}
