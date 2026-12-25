package memory

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// sameCertificate reports whether two registrations are for the same thing.
func sameCertificate(a, b *catalogue.Certificate) bool {
	if a.Pinned != nil || b.Pinned != nil {
		return a.Pinned != nil && b.Pinned != nil && a.KeyHash == b.KeyHash
	}
	return a.CA == b.CA && a.Subject == b.Subject && a.DNSName == b.DNSName
}

func (c *Catalogue) CreateCredential(_ context.Context, k catalogue.Credential) error {
	if err := k.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if _, err := get(c.accounts, k.Account, "account"); err != nil {
		return err
	}
	if t := k.Certificate; t != nil {
		for _, other := range c.credentials {
			if other.Certificate != nil && sameCertificate(t, other.Certificate) {
				return fmt.Errorf("%w: the certificate is registered already", model.ErrExists)
			}
		}
		copied := *t
		copied.Expires = t.Expires.Truncate(time.Millisecond)
		k.Certificate = &copied
	}
	k.Created = clip(k.Created)
	k.LastUsed = time.Time{}
	c.credentials = append(c.credentials, k)
	c.record(k.Creation())
	return nil
}

func (c *Catalogue) ListCredentials(_ context.Context, r model.AccountRef) (out []catalogue.Credential, err error) {
	defer c.lock()()
	if _, err := get(c.accounts, r, "account"); err != nil {
		return nil, err
	}
	for _, k := range c.credentials {
		if k.Account == r {
			if k.Certificate != nil {
				copied := *k.Certificate
				k.Certificate = &copied
			}
			out = append(out, k)
		}
	}
	slices.SortStableFunc(out, func(a, b catalogue.Credential) int { return a.Created.At.Compare(b.Created.At) })
	return out, nil
}

func (c *Catalogue) RevokeCredential(_ context.Context, r model.AccountRef, id string, by catalogue.Created) error {
	defer c.lock()()
	i := slices.IndexFunc(c.credentials, func(k catalogue.Credential) bool { return k.Account == r && k.ID == id })
	if i < 0 {
		return need(false, "credential", id)
	}
	c.record(c.credentials[i].Revocation(by))
	c.credentials = slices.Delete(c.credentials, i, i+1)
	return nil
}

func (c *Catalogue) Authenticate(_ context.Context, r model.AccountRef, hash [32]byte) (catalogue.Account, string, error) {
	defer c.lock()()
	i := slices.IndexFunc(c.credentials, func(k catalogue.Credential) bool {
		return k.Account == r && k.Certificate == nil && k.Hash == hash
	})
	if i < 0 || c.accounts[r].Disabled {
		return catalogue.Account{}, "", model.ErrBadSecret
	}
	return *c.accounts[r], c.credentials[i].ID, nil
}

func (c *Catalogue) AuthenticateCertificate(_ context.Context, p catalogue.Presented) (catalogue.Account, string, error) {
	defer c.lock()()
	var pinned, named []catalogue.Credential
	for _, k := range c.credentials {
		switch t := k.Certificate; {
		case t == nil:
		case t.Pinned != nil:
			if t.KeyHash == p.KeyHash {
				pinned = append(pinned, k)
			}
		case slices.Contains(p.CAs, t.CA) && (t.Subject != "" && t.Subject == p.Subject || t.DNSName != "" && slices.Contains(p.DNSNames, t.DNSName)):
			named = append(named, k)
		}
	}
	found := pinned
	if len(found) == 0 {
		found = named
	}
	if len(found) == 0 {
		return catalogue.Account{}, "", model.ErrUnknownCertificate
	}
	for _, k := range found {
		if k.Account != found[0].Account {
			return catalogue.Account{}, "", model.ErrAmbiguousCertificate
		}
	}
	a := c.accounts[found[0].Account]
	if a.Disabled {
		return catalogue.Account{}, "", model.ErrUnknownCertificate
	}
	for _, k := range found {
		if last, ok := c.news[k.ID]; !ok || !p.At.Before(last.Add(catalogue.CertificateNews)) {
			if e := p.Expires.Truncate(time.Millisecond); !e.Equal(k.Certificate.Expires) {
				k.Certificate.Expires = e
				c.news[k.ID] = p.At
			}
		}
	}
	return *a, found[0].ID, nil
}
