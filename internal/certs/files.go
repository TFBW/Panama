package certs

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"fmt"
	"log/slog"
	"os"
	"sync/atomic"
	"time"
)

const (
	pollEvery = 10 * time.Second // there are few files, and they are small
	warnEvery = 24 * time.Hour
	warnAhead = 30 * 24 * time.Hour
)

// Files keeps what was read from files the same as what is in them.
// Certificates are replaced routinely, often by some other program, and nobody
// should have to remember to restart the server.
type Files struct {
	sources     []*source
	authorities Authorities
	expiries    []func() []expiry
	servers     map[string]*atomic.Pointer[tls.Certificate]
}

// source is a set of files that are used together.
type source struct {
	what  string
	paths []string
	seen  [32]byte
	error string // the last thing said about it
	use   func(contents [][]byte) error
}

type expiry struct {
	what  string
	at    time.Time
	ahead time.Duration // how long before that to say something
}

// refresh reads the files, and uses them if they have changed.
func (s *source) refresh() (changed bool, err error) {
	var contents [][]byte
	h := sha256.New()
	for _, p := range s.paths {
		b, err := os.ReadFile(p)
		if err != nil {
			return false, err
		}
		contents = append(contents, b)
		sum := sha256.Sum256(b)
		h.Write(sum[:])
	}
	seen := [32]byte(h.Sum(nil))
	if seen == s.seen {
		return false, nil
	}
	// Remember them even if they are of no use, so as to complain only once.
	// If they were read halfway through being replaced, they will change again.
	s.seen = seen
	if err := s.use(contents); err != nil {
		return false, err
	}
	return true, nil
}

func (f *Files) add(what string, use func([][]byte) error, paths ...string) error {
	s := &source{what: what, paths: paths, use: use}
	if _, err := s.refresh(); err != nil {
		return fmt.Errorf("%s: %w", what, err)
	}
	f.sources = append(f.sources, s)
	return nil
}

// AddServer loads the certificate that a port, called what, presents to its clients, with any
// that connect it to its CA, and its key.
func (f *Files) AddServer(what, certificate, key string) (func(*tls.ClientHelloInfo) (*tls.Certificate, error), error) {
	info, err := os.Stat(key)
	if err != nil {
		return nil, fmt.Errorf("the %s port: %w", what, err)
	} else if info.Mode().Perm()&0o007 != 0 {
		return nil, fmt.Errorf("the %s port: anyone on this machine can use the private key; make it private with: chmod o= %s", what, key)
	}
	current := new(atomic.Pointer[tls.Certificate])
	err = f.add("the "+what+" port", func(b [][]byte) error {
		c, err := tls.X509KeyPair(b[0], b[1])
		if err == nil {
			current.Store(&c)
		}
		return err
	}, certificate, key)
	if err != nil {
		return nil, err
	}
	f.expiries = append(f.expiries, func() []expiry {
		return []expiry{{"the certificate of the " + what + " port", current.Load().Leaf.NotAfter, warnAhead}}
	})
	if f.servers == nil {
		f.servers = map[string]*atomic.Pointer[tls.Certificate]{}
	}
	f.servers[what] = current
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return current.Load(), nil }, nil
}

// AddAuthority loads a CA whose certificates may identify clients. Its
// revocation list is optional.
func (f *Files) AddAuthority(name, certificate, revocationList string) error {
	paths := []string{certificate}
	if revocationList != "" {
		paths = append(paths, revocationList)
	}
	current := new(atomic.Pointer[authority])
	err := f.add("client CA "+name, func(b [][]byte) error {
		var list []byte
		if len(b) > 1 {
			list = b[1]
		}
		a, err := newAuthority(name, b[0], list)
		if err == nil {
			current.Store(a)
		}
		return err
	}, paths...)
	if err != nil {
		return err
	}
	f.authorities.list = append(f.authorities.list, current)
	f.expiries = append(f.expiries, func() (out []expiry) {
		a := current.Load()
		for _, c := range a.certs {
			out = append(out, expiry{"a certificate of client CA " + name, c.NotAfter, warnAhead})
		}
		for _, l := range a.revoked {
			if !l.NextUpdate.IsZero() {
				// These are replaced every few days or weeks, so say nothing
				// until one is late. It is still used, since what it revokes is
				// still revoked.
				out = append(out, expiry{"the revocation list of client CA " + name, l.NextUpdate, 0})
			}
		}
		return out
	})
	return nil
}

// ServerExpiry returns when the certificate that is given to clients expires, by
// what was given to AddServer.
func (f *Files) ServerExpiry() map[string]time.Time {
	out := map[string]time.Time{}
	for what, c := range f.servers {
		out[what] = c.Load().Leaf.NotAfter
	}
	return out
}

// Authorities returns the CAs that were added.
func (f *Files) Authorities() *Authorities { return &f.authorities }

// Refresh uses whatever has changed. If something new is of no use, it says so
// and carries on with the old.
func (f *Files) Refresh(log *slog.Logger) {
	for _, s := range f.sources {
		if changed, err := s.refresh(); err != nil {
			if s.error != err.Error() { // once is enough
				log.Error("a certificate cannot be replaced, so the old one stays in use", "for", s.what, "error", err)
			}
			s.error = err.Error()
		} else if changed {
			s.error = ""
			log.Info("certificate replaced", "for", s.what)
		}
	}
}

// Warn mentions whatever has expired or soon will.
func (f *Files) Warn(log *slog.Logger, now time.Time) {
	for _, fn := range f.expiries {
		for _, e := range fn() {
			if e.at.Before(now) {
				log.Error("expired: "+e.what, "on", e.at.UTC().Format(day))
			} else if e.at.Before(now.Add(e.ahead)) {
				log.Warn("expiring soon: "+e.what, "on", e.at.UTC().Format(day))
			}
		}
	}
}

// Watch keeps refreshing and warning until ctx ends.
func (f *Files) Watch(ctx context.Context, log *slog.Logger) {
	f.Warn(log, time.Now())
	poll, warn := time.NewTicker(pollEvery), time.NewTicker(warnEvery)
	defer poll.Stop()
	defer warn.Stop()
	for {
		select {
		case <-poll.C:
			f.Refresh(log)
		case <-warn.C:
			f.Warn(log, time.Now())
		case <-ctx.Done():
			return
		}
	}
}

// TLS is the configuration for a port. If ask is true, clients may present
// certificates.
//
// TLS itself does not judge those. It could only end the connection, with an
// error that means nothing to most people. Instead Authorities.Judge does, and
// the client gets an explanation.
func TLS(certificate func(*tls.ClientHelloInfo) (*tls.Certificate, error), ask bool) *tls.Config {
	c := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: certificate}
	if ask {
		c.ClientAuth = tls.RequestClientCert
	}
	return c
}
