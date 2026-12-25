package memory

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) work(w *claim) catalogue.Work {
	return catalogue.Work{Item: w.id, Subscription: w.subscription, Account: w.account, Worker: w.worker, Claimed: w.at,
		Claims: len(w.d.claims), Pending: c.pending(w.d)}
}

func (c *Catalogue) Claim(_ context.Context, r catalogue.Claim) (catalogue.Work, bool, error) {
	if err := r.Check(); err != nil {
		return catalogue.Work{}, false, err
	}
	defer c.lock()()
	s, err := c.find(r.Account, r.Subscription)
	if err != nil {
		return catalogue.Work{}, false, err
	}
	if !s.Queue {
		return catalogue.Work{}, false, fmt.Errorf("%w: %s", model.ErrNotQueue, r.Subscription)
	}
	i := slices.IndexFunc(s.deliveries, (*delivery).waiting)
	if i < 0 {
		return catalogue.Work{}, false, nil
	}
	d := s.deliveries[i]
	w := &claim{id: catalogue.NewID(r.At), worker: r.Worker, account: r.Account, subscription: r.Subscription, at: r.At.Truncate(time.Millisecond), d: d}
	d.claims = append(d.claims, w)
	c.claims = append(c.claims, w)
	return c.work(w), true, nil
}

func (c *Catalogue) listWork(limit int, include func(*claim) bool) (out []catalogue.Work) {
	for _, w := range c.claims {
		if !w.ended && include(w) && len(out) < limit {
			out = append(out, c.work(w))
		}
	}
	return out
}

func (c *Catalogue) Work(_ context.Context, by model.AccountRef, limit int) ([]catalogue.Work, error) {
	defer c.lock()()
	if _, err := get(c.accounts, by, "account"); err != nil {
		return nil, err
	}
	return c.listWork(limit, func(w *claim) bool { return w.account == by }), nil
}

func (c *Catalogue) Claimed(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, limit int) ([]catalogue.Work, error) {
	defer c.lock()()
	if _, err := c.findOpen(by, ref, true); err != nil {
		return nil, err
	}
	return c.listWork(limit, func(w *claim) bool { return w.subscription == ref }), nil
}

func (c *Catalogue) findWork(by model.AccountRef, item string) (*claim, error) {
	i := slices.IndexFunc(c.claims, func(w *claim) bool { return w.id == item && w.account == by })
	if i < 0 || c.claims[i].ended && c.claims[i].outcome == "" {
		return nil, need(false, "work item", item)
	}
	return c.claims[i], nil
}

func (c *Catalogue) FetchWork(_ context.Context, by model.AccountRef, item string, at time.Time) (catalogue.Work, error) {
	defer c.lock()()
	w, err := c.findWork(by, item)
	if err != nil {
		return catalogue.Work{}, err
	}
	if w.ended {
		return catalogue.Work{}, need(false, "work item", item)
	}
	if _, err := c.find(by, w.subscription); err != nil {
		return catalogue.Work{}, err
	}
	if c.blobs[w.d.m.fp].damaged {
		return catalogue.Work{}, model.ErrDamaged
	}
	w.d.fetch(at)
	s := c.subscriptions[w.subscription]
	s.Activity.Fetched = later(s.Activity.Fetched, at)
	return c.work(w), nil
}

func (c *Catalogue) FinishWork(_ context.Context, by model.AccountRef, item string, fp *model.Fingerprint, at time.Time) error {
	defer c.lock()()
	w, err := c.findWork(by, item)
	if err != nil {
		return err
	}
	if fp != nil && *fp != w.d.m.fp {
		return model.ErrMismatch
	}
	if w.ended && w.outcome != catalogue.Acknowledged {
		return settled(w.outcome)
	}
	if !w.ended {
		c.subscriptions[w.subscription].acknowledge(w.d, at)
	}
	return nil
}

func (c *Catalogue) Requeue(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, id string, at time.Time) error {
	defer c.lock()()
	s, err := c.findOpen(by, ref, true)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(s.deliveries, func(d *delivery) bool { return d.m.id == id })
	if i < 0 {
		return need(false, "message", id)
	}
	d := s.deliveries[i]
	w := d.current()
	if !s.Queue && w == nil {
		return fmt.Errorf("%w: %s", model.ErrNotQueue, ref)
	}
	if d.waiting() {
		return nil
	}
	if d.state != catalogue.Waiting && d.state != catalogue.Acknowledged {
		return settled(d.state)
	}
	if err := d.m.kept(); err != nil {
		return err
	}
	if w != nil {
		w.ended = true
	}
	c.record(catalogue.RequeueEvent(ref, id, by, at))
	d.state, d.settled, d.requeued = catalogue.Waiting, time.Time{}, at.Truncate(time.Millisecond)
	return nil
}
