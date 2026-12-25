package core

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// sightings remembers who was seen when, until RecordSeen writes it down.
// Clients ask often whether there is anything new, and a write to the disk each
// time would be a waste. The price is that a crash loses the last few seconds.
type sightings struct {
	mu sync.Mutex
	catalogue.Sightings
}

func see[K comparable](m *map[K]time.Time, k K, at time.Time) {
	if *m == nil {
		*m = map[K]time.Time{}
	}
	if at.After((*m)[k]) {
		(*m)[k] = at
	}
}

// sawAccount notes that an account proved who it is.
func (s *Storage) sawAccount(a model.AccountRef, credential string) {
	now := s.Now()
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	see(&s.seen.Accounts, a, now)
	see(&s.seen.Credentials, credential, now)
}

// sawPerson notes that somebody used a session.
func (s *Storage) sawPerson(a model.AccountRef) {
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	see(&s.seen.Accounts, a, s.Now())
}

// saw notes that a subscriber asked for something. What came of that does not
// matter, unless it was not a subscriber.
func (s *Storage) saw(ref model.SubscriptionRef, err error) {
	if errors.Is(err, model.ErrNotSubscriber) || errors.Is(err, model.ErrNotFound) {
		return
	}
	now := s.Now()
	s.seen.mu.Lock()
	defer s.seen.mu.Unlock()
	see(&s.seen.Subscriptions, ref, now)
}

// RecordSeen puts what was seen since the last time in the catalogue. Call it
// now and then, and before stopping.
func (s *Storage) RecordSeen(ctx context.Context) error {
	s.seen.mu.Lock()
	latest := s.seen.Sightings
	s.seen.Sightings = catalogue.Sightings{}
	s.seen.mu.Unlock()
	if len(latest.Accounts)+len(latest.Credentials)+len(latest.Subscriptions) == 0 {
		return nil
	}
	err := s.Catalogue.Seen(ctx, latest)
	if err != nil {
		// Try again next time.
		s.seen.mu.Lock()
		defer s.seen.mu.Unlock()
		for k, at := range latest.Accounts {
			see(&s.seen.Accounts, k, at)
		}
		for k, at := range latest.Credentials {
			see(&s.seen.Credentials, k, at)
		}
		for k, at := range latest.Subscriptions {
			see(&s.seen.Subscriptions, k, at)
		}
	}
	return err
}
