package memory

import (
	"context"
	"fmt"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

type session struct {
	catalogue.Session
	used time.Time
}

func (c *Catalogue) endSessions(which func([32]byte, *session) bool) {
	for h, s := range c.sessions {
		if which(h, s) {
			delete(c.sessions, h)
		}
	}
}

func (c *Catalogue) SetPassword(_ context.Context, r model.AccountRef, p catalogue.Password, keep [32]byte) error {
	defer c.lock()()
	a, err := get(c.accounts, r, "account")
	if err != nil {
		return err
	} else if a.Kind != catalogue.Person {
		return fmt.Errorf("%w: %s", model.ErrNotPerson, r)
	}
	p.Expires, p.Changed = p.Expires.Truncate(time.Millisecond), clip(p.Changed)
	c.passwords[r] = p
	c.endSessions(func(h [32]byte, s *session) bool { return s.Account == r && h != keep })
	c.record(catalogue.PasswordEvent(r, p))
	return nil
}

func (c *Catalogue) GetPassword(_ context.Context, r model.AccountRef) (catalogue.Password, error) {
	defer c.lock()()
	p, ok := c.passwords[r]
	if !ok || c.accounts[r].Disabled {
		return catalogue.Password{}, model.ErrBadSecret
	}
	return p, nil
}

func (c *Catalogue) StartSession(_ context.Context, s catalogue.Session, password string) error {
	defer c.lock()()
	if p, ok := c.passwords[s.Account]; !ok || c.accounts[s.Account].Disabled || p.Hash != password {
		return model.ErrBadSecret
	}
	s.Started = s.Started.Truncate(time.Millisecond)
	c.sessions[s.Hash] = &session{s, s.Started}
	c.record(s.Creation())
	return nil
}

func (s *session) over(now time.Time, limits catalogue.SessionLimits) bool {
	now = now.Truncate(time.Millisecond)
	return !s.used.After(now.Add(-limits.Idle)) || !s.Started.After(now.Add(-limits.Total))
}

func (c *Catalogue) UseSession(_ context.Context, hash [32]byte, now time.Time, limits catalogue.SessionLimits) (catalogue.Account, bool, error) {
	defer c.lock()()
	s := c.sessions[hash]
	if s == nil || s.over(now, limits) || c.accounts[s.Account].Disabled {
		return catalogue.Account{}, false, model.ErrNoSession
	}
	if now = now.Truncate(time.Millisecond); now.Sub(s.used) >= catalogue.SessionNews {
		s.used = now
	}
	return *c.accounts[s.Account], c.passwords[s.Account].Temporary, nil
}

func (c *Catalogue) EndSession(_ context.Context, hash [32]byte) error {
	defer c.lock()()
	delete(c.sessions, hash)
	return nil
}

func (c *Catalogue) PruneSessions(_ context.Context, now time.Time, limits catalogue.SessionLimits) error {
	defer c.lock()()
	c.endSessions(func(_ [32]byte, s *session) bool { return s.over(now, limits) })
	return nil
}
