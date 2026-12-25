package memory

import (
	"context"
	"slices"
	"time"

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

func (c *Catalogue) Expire(_ context.Context, now time.Time) (map[model.SubscriptionRef]int, error) {
	defer c.lock()()
	now = now.Truncate(time.Millisecond)
	out := map[model.SubscriptionRef]int{}
	owed := map[*message]bool{}
	somebody := map[*message]bool{}
	for ref, s := range c.subscriptions {
		limit := now.Add(-c.channels[ref.ChannelRef].Keep())
		for _, d := range s.deliveries {
			somebody[d.m] = true
			if !d.owed() {
				continue
			}
			since := d.since()
			w := d.current()
			if w != nil {
				since = w.at
			}
			if since.After(limit) {
				owed[d.m] = true
				continue
			}
			if w != nil {
				w.ended, w.expired = true, true
			}
			d.missed = true
			s.Activity.Missed = later(s.Activity.Missed, now)
			s.Activity.Misses++
			out[ref]++
		}
	}
	for _, m := range c.messages {
		ch := c.channels[m.publisher.ChannelRef]
		if !owed[m] && (!m.at.After(now.Add(-ch.Keep())) || ch.EarlyRelease && somebody[m]) {
			m.done = true
		}
	}
	return out, nil
}

func (c *Catalogue) TakeGarbage(_ context.Context, now time.Time, keep time.Duration, limit int) (out []content.Key, _ error) {
	defer c.lock()()
	needed := map[model.Fingerprint]bool{}
	for id, s := range c.staging {
		if s.published == nil {
			needed[id.fp] = true
		}
	}
	for _, m := range c.messages {
		if !m.done {
			needed[m.fp] = true
		}
	}
	now = now.Truncate(time.Millisecond)
	for fp, b := range c.blobs {
		if needed[fp] {
			continue
		}
		if b.unneeded.IsZero() {
			b.unneeded = now
		}
		if !b.unneeded.After(now.Add(-keep)) && len(out) < limit {
			out = append(out, b.key)
			delete(c.blobs, fp)
		}
	}
	slices.Sort(out)
	return out, nil
}
