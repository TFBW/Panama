package core

import (
	"context"
	"io"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// Claim moves the oldest message in a queue to an account's work area. If
// there is nothing, it waits as Pending does, and may return false.
func (s *Storage) Claim(ctx context.Context, by model.AccountRef, sub model.SubscriptionRef, worker string, wait time.Duration, stop <-chan struct{}) (w catalogue.Work, ok bool, err error) {
	err = s.await(ctx, wait, stop, func() (bool, error) {
		w, ok, err = s.Catalogue.Claim(ctx, catalogue.Claim{Account: by, Subscription: sub, Worker: worker, At: s.Now()})
		s.saw(sub, err)
		return ok, err
	})
	return w, ok, err
}

// FetchWork opens the content of an item in an account's work area. The caller
// must close it.
func (s *Storage) FetchWork(ctx context.Context, by model.AccountRef, item string) (catalogue.Work, io.ReadSeekCloser, error) {
	w, err := s.Catalogue.FetchWork(ctx, by, item, s.Now())
	if err != nil {
		return w, nil, err
	}
	s.saw(w.Subscription, nil)
	f, err := s.open(ctx, w.Pending, func() (catalogue.Pending, error) {
		w, err := s.Catalogue.FetchWork(ctx, by, item, s.Now())
		return w.Pending, err
	})
	return w, f, err
}

// FinishWork removes an item from an account's work area, because the work is
// done.
func (s *Storage) FinishWork(ctx context.Context, by model.AccountRef, item string, fp *model.Fingerprint) error {
	return s.Catalogue.FinishWork(ctx, by, item, fp, s.Now())
}

// Requeue puts a message back in its queue, whether or not it was finished.
func (s *Storage) Requeue(ctx context.Context, by model.AccountRef, sub model.SubscriptionRef, message string) error {
	err := s.Catalogue.Requeue(ctx, by, sub, message, s.Now())
	if err == nil {
		s.arrivals.set() // somebody may be waiting for work
	}
	return err
}
