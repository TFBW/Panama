package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) allows(ref model.ChannelRef, what func(catalogue.Stage) bool) error {
	if ch := c.channels[ref]; !what(ch.Stage) {
		return ch.Stage.Refusal(ref, ch.Notice)
	}
	return nil
}

func (c *Catalogue) withStage(p catalogue.Publisher) catalogue.Publisher {
	p.ChannelStage = c.channels[p.ChannelRef].Stage
	return p
}

func ended(kind string, ref fmt.Stringer) error {
	return fmt.Errorf("%w: %s %s", model.ErrEnded, kind, ref)
}

func (m *message) kept() error {
	if !m.withdrawal.At.IsZero() {
		return fmt.Errorf("%w: it was withdrawn", model.ErrSettled)
	} else if m.done {
		return fmt.Errorf("%w: its content is no longer kept", model.ErrSettled)
	}
	return nil
}

func (d *delivery) fetch(at time.Time) {
	d.fetched = at.Truncate(time.Millisecond)
	if d.first.IsZero() {
		d.first = d.fetched
	}
}

func (s *subscription) cancel(at time.Time, which func(*delivery) bool) {
	for _, d := range s.deliveries {
		if d.owed() && which(d) {
			d.settle(catalogue.Cancelled, at)
		}
	}
}

func (c *Catalogue) EndPublisher(_ context.Context, ref model.PublisherRef, why catalogue.Note) error {
	defer c.lock()()
	if _, err := get(c.channels, ref.ChannelRef, "channel"); err != nil {
		return err
	}
	p, err := get(c.publishers, ref, "publisher")
	if err != nil {
		return err
	}
	if !p.Ended.IsZero() {
		return ended("publisher", ref)
	}
	n, err := catalogue.EndingNote(why)
	if err != nil {
		return err
	}
	p.Ended = why.At.Truncate(time.Millisecond)
	p.Version++
	about := catalogue.Subject{Channel: ref.ChannelRef, Publisher: ref.Publisher}
	c.addNote(about, n)
	c.record(catalogue.EndingEvent(about, why))
	return nil
}

func (c *Catalogue) EndSubscription(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, why catalogue.Note) error {
	defer c.lock()()
	s, err := c.findFor(by, ref, true)
	if err != nil {
		return err
	}
	if !s.Ended.IsZero() {
		return ended("subscription", ref)
	}
	n, err := catalogue.EndingNote(why)
	if err != nil {
		return err
	}
	s.Ended = why.At.Truncate(time.Millisecond)
	s.Version++
	s.cancel(why.At, func(*delivery) bool { return true })
	about := catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription}
	c.addNote(about, n)
	c.record(catalogue.EndingEvent(about, why))
	return nil
}

func (c *Catalogue) findMessage(ch model.ChannelRef, id string) (int, error) {
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return 0, err
	}
	i := slices.IndexFunc(c.messages, func(m *message) bool { return m.id == id && m.publisher.ChannelRef == ch })
	return i, need(i >= 0, "message", id)
}

func (c *Catalogue) Withdraw(_ context.Context, by model.AccountRef, ch model.ChannelRef, id string, why catalogue.Note) error {
	defer c.lock()()
	if _, err := get(c.accounts, by, "account"); err != nil {
		return err
	}
	i, err := c.findMessage(ch, id)
	if err != nil {
		return err
	}
	m := c.messages[i]
	p := c.publishers[m.publisher]
	if !c.manages(by, ch.Group) && !(p.Ended.IsZero() && slices.Contains(p.Accounts, by)) {
		return fmt.Errorf("%w: only the publisher of a message can withdraw it, or whoever manages the channel", model.ErrNotPublisher)
	}
	if !m.withdrawal.At.IsZero() {
		return fmt.Errorf("%w: message %s was withdrawn", model.ErrEnded, id)
	}
	n, err := catalogue.WithdrawalNote(id, m.name, why)
	if err != nil {
		return err
	}
	c.addNote(catalogue.Subject{Channel: ch}, n)
	m.done, m.withdrawal = true, catalogue.Withdrawal{At: why.At.Truncate(time.Millisecond), By: why.Author, Reason: why.Text}
	c.channels[ch].Withdrawals++
	c.record(catalogue.WithdrawalEvent(ch, id, m.name, why))
	for _, s := range c.subscriptions {
		s.cancel(why.At, func(d *delivery) bool { return d.m == m })
	}
	return nil
}

func (c *Catalogue) describe(m *message) catalogue.Message {
	out := catalogue.Message{ID: m.id, Fingerprint: m.fp, Name: m.name, Description: m.description, Publisher: m.publisher.Publisher, By: m.account,
		Published: m.at, Uploaded: m.uploaded, Kept: !m.done, Withdrawal: m.withdrawal}
	if b := c.blobs[m.fp]; b != nil {
		if out.Kept {
			out.Damaged, out.Content = b.damaged, b.key
		}
	}
	for ref, s := range c.subscriptions {
		for _, d := range s.deliveries {
			if d.m == m {
				state := d.state
				if d.current() != nil {
					state = catalogue.Claimed
				}
				out.Deliveries = append(out.Deliveries, catalogue.Delivery{Subscription: ref.Subscription, State: state, First: d.first, Last: d.fetched, Settled: d.settled})
			}
		}
	}
	slices.SortFunc(out.Deliveries, func(a, b catalogue.Delivery) int { return cmp.Compare(a.Subscription, b.Subscription) })
	return out
}

func (c *Catalogue) ListMessages(_ context.Context, ch model.ChannelRef, before string, limit int) (out []catalogue.Message, err error) {
	defer c.lock()()
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return nil, err
	}
	first := len(c.messages)
	if before != "" {
		if first, err = c.findMessage(ch, before); err != nil {
			return nil, err
		}
	}
	for _, m := range slices.Backward(c.messages[:first]) {
		if m.publisher.ChannelRef == ch && len(out) < limit {
			out = append(out, c.describe(m))
		}
	}
	return out, nil
}

func (c *Catalogue) GetMessage(_ context.Context, ch model.ChannelRef, id string) (catalogue.Message, error) {
	defer c.lock()()
	i, err := c.findMessage(ch, id)
	if err != nil {
		return catalogue.Message{}, err
	}
	return c.describe(c.messages[i]), nil
}

func (c *Catalogue) Involved(_ context.Context, a model.AccountRef, ch model.ChannelRef) (bool, error) {
	defer c.lock()()
	if _, err := get(c.accounts, a, "account"); err != nil {
		return false, err
	}
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return false, err
	}
	for _, p := range c.publishers {
		if p.ChannelRef == ch && p.Ended.IsZero() && slices.Contains(p.Accounts, a) {
			return true, nil
		}
	}
	for _, s := range c.subscriptions {
		if s.ChannelRef == ch && s.Ended.IsZero() && slices.Contains(s.Accounts, a) {
			return true, nil
		}
	}
	return false, nil
}

func (c *Catalogue) Prune(_ context.Context, before time.Time, limit int) (int, error) {
	defer c.lock()()
	before = before.Truncate(time.Millisecond)
	gone := map[*message]bool{}
	old := slices.DeleteFunc(slices.Clone(c.messages), func(m *message) bool { return !m.done || !m.at.Before(before) })
	slices.SortStableFunc(old, func(a, b *message) int { return a.at.Compare(b.at) })
	for _, m := range old[:min(limit, len(old))] {
		gone[m] = true
	}
	c.messages = slices.DeleteFunc(c.messages, func(m *message) bool { return gone[m] })
	c.claims = slices.DeleteFunc(c.claims, func(w *claim) bool { return gone[w.d.m] })
	for _, s := range c.subscriptions {
		s.deliveries = slices.DeleteFunc(s.deliveries, func(d *delivery) bool { return gone[d.m] })
	}
	for _, s := range c.staging {
		if s.published != nil {
			s.published = slices.DeleteFunc(s.published, func(m *message) bool { return gone[m] })
		}
	}
	return len(gone), nil
}

func (c *Catalogue) LeastChecked(context.Context) (key content.Key, at time.Time, ok bool, _ error) {
	defer c.lock()()
	for _, b := range c.blobs {
		if !ok || b.checked.Before(at) {
			key, at, ok = b.key, b.checked, true
		}
	}
	return key, at, ok, nil
}

func (c *Catalogue) Checked(_ context.Context, key content.Key, at time.Time, sound bool) (bool, error) {
	defer c.lock()()
	for _, b := range c.blobs {
		if b.key == key {
			news := b.damaged == sound
			b.checked, b.damaged = at.Truncate(time.Millisecond), !sound
			return news, nil
		}
	}
	return false, nil
}
