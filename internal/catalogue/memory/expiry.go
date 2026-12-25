package memory

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) ExpireStaging(_ context.Context, now time.Time) (map[model.AccountRef]int, error) {
	defer c.lock()()
	out := map[model.AccountRef]int{}
	for id, s := range c.staging {
		if s.expires.UnixMilli() <= now.UnixMilli() {
			if s.published == nil {
				out[id.account]++
			}
			delete(c.staging, id)
		}
	}
	return out, nil
}

// deliveries returns those of a message.
func (c *Catalogue) deliveries(m *message) (out []*delivery) {
	for _, s := range c.subscriptions {
		for _, d := range s.deliveries {
			if d.m == m {
				out = append(out, d)
			}
		}
	}
	return out
}

// giveUp makes a message let go of its content. Whoever is still owed it has
// missed it.
func (c *Catalogue) giveUp(m *message, now time.Time, out *catalogue.Removed) {
	m.done = true
	for ref, s := range c.subscriptions {
		for _, d := range s.deliveries {
			if d.m != m || !d.owed() {
				continue
			}
			d.settle(catalogue.Missed, now)
			s.Activity.Missed = later(s.Activity.Missed, now)
			s.Activity.Misses++
			if out.Missed == nil {
				out.Missed = map[model.SubscriptionRef]int{}
			}
			out.Missed[ref]++
		}
	}
}

// needed reports whether anything needs some content.
func (c *Catalogue) needed(fp model.Fingerprint) bool {
	return c.staged(fp) || slices.ContainsFunc(c.messages, func(m *message) bool { return m.fp == fp && !m.done })
}

func (c *Catalogue) staged(fp model.Fingerprint) bool {
	for id, s := range c.staging {
		if id.fp == fp && s.published == nil {
			return true
		}
	}
	return false
}

func (c *Catalogue) forget(fp model.Fingerprint, out *catalogue.Removed) {
	if b := c.blobs[fp]; b != nil && !c.needed(fp) {
		out.Files, out.Bytes = append(out.Files, b.key), out.Bytes+fp.Length
		delete(c.blobs, fp)
	}
}

func (c *Catalogue) Shred(_ context.Context, now time.Time) (out catalogue.Removed, next time.Time, _ error) {
	defer c.lock()()
	now = now.Truncate(time.Millisecond)
	for _, m := range c.messages {
		deadline := c.channels[m.publisher.ChannelRef].Deadline(m.at)
		switch {
		case m.done || deadline.IsZero():
		case !deadline.After(now):
			c.giveUp(m, now, &out)
			c.forget(m.fp, &out)
		case next.IsZero() || deadline.Before(next):
			next = deadline
		}
	}
	c.recordMissed(out, now)
	return out, next, nil
}

// free reports whether a message's own guarantee is over.
func (c *Catalogue) free(m *message, now time.Time) bool {
	return !m.at.Add(c.channels[m.publisher.ChannelRef].Min()).After(now)
}

// unmissed reports whether it has no guarantee, and nobody would miss it.
func (c *Catalogue) unmissed(m *message, now time.Time) bool {
	return c.free(m, now) && !slices.ContainsFunc(c.deliveries(m), (*delivery).owed)
}

// unguarded reports whether it has no guarantee, whoever would miss it.
func (c *Catalogue) unguarded(m *message, now time.Time) bool {
	limit := now.Add(-c.channels[m.publisher.ChannelRef].Min())
	return c.free(m, now) && !slices.ContainsFunc(c.deliveries(m), func(d *delivery) bool { return d.owed() && d.since().After(limit) })
}

// ripe reports whether it is unguarded, and either nobody would miss it, or it
// has a deadline.
func (c *Catalogue) ripe(m *message, now time.Time) bool {
	return c.unguarded(m, now) && (c.channels[m.publisher.ChannelRef].MaxDays != nil || c.unmissed(m, now))
}

// giveable reports whether content could go, if messages of some kind gave it up.
func (c *Catalogue) giveable(fp model.Fingerprint, kind func(*message) bool) bool {
	some := false
	for _, m := range c.messages {
		if m.fp == fp && !m.done {
			if some = true; !kind(m) {
				return false
			}
		}
	}
	return some && !c.staged(fp)
}

func (c *Catalogue) Reclaim(_ context.Context, now time.Time, bytes int64) (out catalogue.Removed, ok bool, _ error) {
	defer c.lock()()
	now = now.Truncate(time.Millisecond)
	type candidate struct {
		fp    model.Fingerprint
		class int // 0 if it is ripe, or else 1
		due   time.Time
		order int
	}
	compare := func(a, b candidate) int {
		return cmp.Or(cmp.Compare(a.class, b.class), a.due.Compare(b.due), cmp.Compare(a.order, b.order))
	}
	var all []candidate
	for fp := range c.blobs {
		if !c.giveable(fp, func(m *message) bool { return c.unguarded(m, now) }) {
			continue
		}
		class := 1
		if c.giveable(fp, func(m *message) bool { return c.ripe(m, now) }) {
			class = 0
		}
		// It is there until the last message lets go of it.
		var holders []candidate
		for i, m := range c.messages {
			if m.fp == fp && !m.done {
				holders = append(holders, candidate{fp, class, c.channels[m.publisher.ChannelRef].Due(m.at, slices.ContainsFunc(c.deliveries(m), (*delivery).owed)), i})
			}
		}
		all = append(all, slices.MaxFunc(holders, compare))
	}
	slices.SortFunc(all, compare)
	var chosen []model.Fingerprint
	found := int64(0)
	for _, x := range all {
		if found < bytes {
			chosen = append(chosen, x.fp)
			found += x.fp.Length
		}
	}
	if found < bytes {
		return out, false, nil
	}
	for _, fp := range chosen {
		for _, m := range c.messages {
			if m.fp == fp && !m.done {
				c.giveUp(m, now, &out)
			}
		}
		c.forget(fp, &out)
	}
	if len(out.Files) > 0 {
		c.recordMissed(out, now)
		c.record(catalogue.ReclaimedEvent(out, now))
	}
	return out, true, nil
}

func (c *Catalogue) TakeGarbage(_ context.Context, limit int) (out []content.Key, _ error) {
	defer c.lock()()
	for fp, b := range c.blobs {
		if len(out) < limit && !c.needed(fp) {
			out = append(out, b.key)
			delete(c.blobs, fp)
		}
	}
	slices.Sort(out)
	return out, nil
}
