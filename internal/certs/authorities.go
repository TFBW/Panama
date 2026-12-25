// Package certs loads certificates from files, keeps them up to date, and
// judges those that clients present. See section 7.2 of the specification.
package certs

import (
	"bytes"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
)

// Refusal is why a client's certificate was not accepted. The client is told, as
// it can do nothing about a problem that it does not know of.
type Refusal struct{ Code, Message string }

func (r *Refusal) Error() string { return r.Message }

func refuse(code, format string, args ...any) error {
	return &Refusal{code, fmt.Sprintf(format, args...)}
}

const day = "2 January 2006"

// authority is a CA whose certificates may identify clients. While a CA is
// being replaced it may have more than one certificate of its own.
type authority struct {
	name    string
	certs   []*x509.Certificate
	revoked []*x509.RevocationList
}

// Authorities are the CAs whose certificates may identify clients. A nil
// *Authorities has none, but can still judge certificates.
type Authorities struct {
	list []*atomic.Pointer[authority] // in order of the configuration
}

func (a *Authorities) all() (out []*authority) {
	if a != nil {
		for _, p := range a.list {
			out = append(out, p.Load())
		}
	}
	return out
}

// Known reports whether there is a CA of the given name.
func (a *Authorities) Known(name string) bool {
	return slices.ContainsFunc(a.all(), func(c *authority) bool { return c.name == name })
}

// Judge decides what a client's certificate says about it. The first of chain is
// the certificate itself, and the rest are what the client sent to connect it to
// a CA. TLS has already established that the client has the key.
//
// The result does not mean that anyone knows the client. That is for the
// catalogue to say. An error is a *Refusal.
func (a *Authorities) Judge(chain []*x509.Certificate, now time.Time) (catalogue.Presented, error) {
	leaf := chain[0]
	name, err := subject(leaf)
	if err != nil {
		return catalogue.Presented{}, refuse("certificate_refused", "your certificate's subject cannot be read: %v", err)
	}
	p := catalogue.Presented{KeyHash: KeyHash(leaf), Subject: name, Expires: leaf.NotAfter, At: now}
	if err := usable(leaf, name, now); err != nil {
		return p, err
	}
	for _, d := range leaf.DNSNames {
		p.DNSNames = append(p.DNSNames, strings.ToLower(d))
	}

	intermediates := x509.NewCertPool()
	for _, c := range chain[1:] {
		intermediates.AddCert(c)
	}
	for _, ca := range a.all() {
		roots := x509.NewCertPool()
		for _, c := range ca.certs {
			roots.AddCert(c)
		}
		chains, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
		var invalid x509.CertificateInvalidError
		if errors.As(err, &invalid) && invalid.Reason == x509.Expired {
			// The client's own certificate is in date, so it is one above it.
			p.Problem = fmt.Sprintf("a certificate that it depends on, of %q, is valid only from %s to %s",
				invalid.Cert.Subject, invalid.Cert.NotBefore.UTC().Format(day), invalid.Cert.NotAfter.UTC().Format(day))
		}
		if err != nil {
			continue
		}
		if at, ok := ca.revocation(chains); ok {
			return p, refuse("certificate_revoked", "certificate \"%s\" was revoked by its CA on %s", name, at.UTC().Format(day))
		}
		p.CAs = append(p.CAs, ca.name)
	}
	return p, nil
}

// usable decides whether a certificate can be used by a client at all.
func usable(c *x509.Certificate, name string, now time.Time) error {
	switch {
	case now.After(c.NotAfter):
		return refuse("certificate_expired", "certificate \"%s\" expired on %s", name, c.NotAfter.UTC().Format(day))
	case now.Before(c.NotBefore):
		return refuse("certificate_expired", "certificate \"%s\" is not valid until %s; the time here is %s", name, c.NotBefore.UTC().Format(day+" 15:04 UTC"), now.UTC().Format(day+" 15:04 UTC"))
	}
	limited := len(c.ExtKeyUsage)+len(c.UnknownExtKeyUsage) > 0
	if limited && !slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageClientAuth) && !slices.Contains(c.ExtKeyUsage, x509.ExtKeyUsageAny) {
		return refuse("certificate_refused", "certificate \"%s\" was not issued for use by clients (its extended key usage does not include clientAuth)", name)
	}
	return nil
}

// revocation reports whether the CA has revoked anything in one of the chains.
func (a *authority) revocation(chains [][]*x509.Certificate) (time.Time, bool) {
	for _, chain := range chains {
		for i, c := range chain[:len(chain)-1] {
			if !slices.ContainsFunc(a.certs, chain[i+1].Equal) {
				continue // somebody else issued it, and their list is not here
			}
			for _, l := range a.revoked {
				for _, r := range l.RevokedCertificateEntries {
					if r.SerialNumber.Cmp(c.SerialNumber) == 0 {
						return r.RevocationTime, true
					}
				}
			}
		}
	}
	return time.Time{}, false
}

// KeyHash identifies a certificate's key. It stays the same if a certificate is
// renewed with the same key.
func KeyHash(c *x509.Certificate) [32]byte { return sha256.Sum256(c.RawSubjectPublicKeyInfo) }

// ParsePinned reads a certificate that is to identify one client.
func ParsePinned(text string, now time.Time) (*x509.Certificate, error) {
	cs, err := parseCertificates([]byte(text))
	if err != nil {
		return nil, err
	}
	if len(cs) > 1 {
		return nil, errors.New("there must be only one certificate")
	}
	name, err := subject(cs[0])
	if err != nil {
		return nil, fmt.Errorf("the certificate's subject cannot be read: %w", err)
	}
	return cs[0], usable(cs[0], name, now)
}

// EncodePEM is the opposite of parsing one.
func EncodePEM(der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// parseCertificates reads PEM that contains certificates and nothing else.
func parseCertificates(b []byte) (out []*x509.Certificate, err error) {
	err = eachBlock(b, func(p *pem.Block) error {
		if strings.Contains(p.Type, "PRIVATE KEY") {
			return errors.New("this includes a private key, which nobody else should ever see; if it has left the machine it belongs to, replace it")
		}
		if p.Type != "CERTIFICATE" {
			return fmt.Errorf("expected a certificate, and found %q", p.Type)
		}
		c, err := x509.ParseCertificate(p.Bytes)
		out = append(out, c)
		return err
	})
	if err == nil && len(out) == 0 {
		err = errors.New("there is no certificate in PEM form")
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}

func eachBlock(b []byte, fn func(*pem.Block) error) error {
	for {
		p, rest := pem.Decode(b)
		if p == nil {
			if bytes.Contains(b, []byte("-----BEGIN")) {
				return errors.New("part of it is not valid PEM")
			}
			return nil
		}
		if err := fn(p); err != nil {
			return err
		}
		b = rest
	}
}

// newAuthority checks what the files of a CA contain.
func newAuthority(name string, certificate, revocationList []byte) (*authority, error) {
	a := &authority{name: name}
	var err error
	if a.certs, err = parseCertificates(certificate); err != nil {
		return nil, err
	}
	for _, c := range a.certs {
		if !c.BasicConstraintsValid || !c.IsCA {
			return nil, fmt.Errorf("%q is not the certificate of a CA", c.Subject)
		}
	}
	if revocationList == nil {
		return a, nil
	}
	add := func(der []byte) error {
		l, err := x509.ParseRevocationList(der)
		if err != nil {
			return err
		}
		if !slices.ContainsFunc(a.certs, func(c *x509.Certificate) bool { return l.CheckSignatureFrom(c) == nil }) {
			return fmt.Errorf("the revocation list from %q was not signed by this CA", l.Issuer)
		}
		a.revoked = append(a.revoked, l)
		return nil
	}
	err = eachBlock(revocationList, func(p *pem.Block) error {
		if p.Type != "X509 CRL" {
			return fmt.Errorf("expected a revocation list, and found %q", p.Type)
		}
		return add(p.Bytes)
	})
	if err == nil && len(a.revoked) == 0 {
		err = add(revocationList) // the other usual form
	}
	if err != nil {
		return nil, fmt.Errorf("revocation list: %w", err)
	}
	return a, nil
}
