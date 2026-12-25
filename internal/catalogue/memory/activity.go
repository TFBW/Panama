package memory

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) checkSubject(s catalogue.Subject) error {
	if _, err := get(c.channels, s.Channel, "channel"); err != nil {
		return err
	}
	if s.Publisher != "" {
		_, err := get(c.publishers, model.PublisherRef{ChannelRef: s.Channel, Publisher: s.Publisher}, "publisher")
		return err
	}
	if s.Subscription != "" {
		_, err := get(c.subscriptions, model.SubscriptionRef{ChannelRef: s.Channel, Subscription: s.Subscription}, "subscription")
		return err
	}
	return nil
}

func (c *Catalogue) addNote(about catalogue.Subject, n catalogue.Note) catalogue.Note {
	n.ID, n.At = strconv.Itoa(len(c.notes)+1), n.At.Truncate(time.Millisecond)
	c.notes = append(c.notes, note{about, n})
	return n
}

func (c *Catalogue) AddNote(_ context.Context, about catalogue.Subject, n catalogue.Note) (catalogue.Note, error) {
	if err := n.Check(); err != nil {
		return catalogue.Note{}, err
	}
	defer c.lock()()
	if err := c.checkSubject(about); err != nil {
		return catalogue.Note{}, err
	}
	n = c.addNote(about, n)
	c.record(catalogue.NoteEvent(about, n))
	return n, nil
}

func (c *Catalogue) ListNotes(_ context.Context, about catalogue.Subject, before string, limit int) (out []catalogue.Note, err error) {
	defer c.lock()()
	if err := c.checkSubject(about); err != nil {
		return nil, err
	}
	first := len(c.notes) + 1
	if before != "" {
		if first, err = strconv.Atoi(before); err != nil {
			return nil, fmt.Errorf("%w: note %q", model.ErrNotFound, before)
		}
	}
	for i, n := range slices.Backward(c.notes) {
		if i+1 < first && n.about == about && len(out) < limit {
			out = append(out, n.Note)
		}
	}
	return out, nil
}

func (c *Catalogue) Silence(_ context.Context, ref model.SubscriptionRef, until time.Time, why catalogue.Note) error {
	if err := why.Check(); err != nil {
		return err
	}
	defer c.lock()()
	about := catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription}
	if err := c.checkSubject(about); err != nil {
		return err
	}
	if !c.subscriptions[ref].Ended.IsZero() {
		return ended("subscription", ref)
	}
	c.subscriptions[ref].SilencedUntil = until.Truncate(time.Millisecond)
	c.addNote(about, why)
	c.record(catalogue.SilenceEvent(ref, until, why))
	return nil
}

func (c *Catalogue) Reconfirm(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, reviewBy time.Time, n catalogue.Note) error {
	if err := n.Check(); err != nil {
		return err
	}
	defer c.lock()()
	s, err := c.findFor(by, ref, true)
	if err != nil {
		return err
	}
	if !s.Ended.IsZero() {
		return ended("subscription", ref)
	}
	s.ReviewBy = reviewBy
	s.Version++
	c.addNote(catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription}, n)
	c.record(catalogue.ReconfirmationEvent(ref, n))
	return nil
}

func (c *Catalogue) Collections(_ context.Context, ref model.SubscriptionRef, limit int) (out []time.Time, _ error) {
	defer c.lock()()
	s, err := get(c.subscriptions, ref, "subscription")
	if err != nil {
		return nil, err
	}
	for _, d := range slices.Backward(s.deliveries) {
		if d.state == catalogue.Acknowledged && len(out) < limit {
			out = append(out, d.settled)
		}
	}
	return out, nil
}

func (c *Catalogue) ListAccountSubscriptions(_ context.Context, a model.AccountRef, p catalogue.Page) (out []catalogue.Subscription, _ error) {
	defer c.lock()()
	if _, err := get(c.accounts, a, "account"); err != nil {
		return nil, err
	}
	for _, s := range list(c.subscriptions, p, func(k model.SubscriptionRef) (string, bool) {
		return k.String(), slices.Contains(c.subscriptions[k].Accounts, a) && c.subscriptions[k].Ended.IsZero()
	}) {
		out = append(out, c.complete(&s))
	}
	return out, nil
}

func (c *Catalogue) Seen(_ context.Context, s catalogue.Sightings) error {
	defer c.lock()()
	for ref, at := range s.Subscriptions {
		if sub := c.subscriptions[ref]; sub != nil {
			sub.Activity.Seen = later(sub.Activity.Seen, at)
		}
	}
	for ref, at := range s.Accounts {
		if a := c.accounts[ref]; a != nil {
			a.LastSeen = later(a.LastSeen, at)
		}
	}
	for i := range c.credentials {
		if at, ok := s.Credentials[c.credentials[i].ID]; ok {
			c.credentials[i].LastUsed = later(c.credentials[i].LastUsed, at)
		}
	}
	return nil
}

// inOrder returns the keys of a group's records, or of all of them, in order of
// each part of their names.
func inOrder[K comparable, V any](m map[K]V, group string, parts func(K) []string) []K {
	keys := slices.DeleteFunc(slices.Collect(maps.Keys(m)), func(k K) bool { return group != "" && parts(k)[0] != group })
	slices.SortFunc(keys, func(a, b K) int { return slices.Compare(parts(a), parts(b)) })
	return keys
}

func (c *Catalogue) Statistics(_ context.Context, group string, now time.Time) (out catalogue.Statistics, _ error) {
	defer c.lock()()
	if group != "" && c.groups[group] == nil {
		return out, need(false, "group", group)
	}
	for _, k := range inOrder(c.channels, group, func(k model.ChannelRef) []string { return []string{k.Group, k.Channel} }) {
		out.Channels = append(out.Channels, c.withReaders(*c.channels[k]))
	}
	for _, k := range inOrder(c.publishers, group, func(k model.PublisherRef) []string { return []string{k.Group, k.Channel, k.Publisher} }) {
		p := c.withStage(*c.publishers[k])
		p.Accounts = nil
		if !p.Ended.IsZero() || !p.ChannelStage.Collecting() {
			continue
		}
		out.Publishers = append(out.Publishers, p)
	}
	for _, k := range inOrder(c.subscriptions, group, func(k model.SubscriptionRef) []string { return []string{k.Group, k.Channel, k.Subscription} }) {
		s := c.complete(c.subscriptions[k])
		s.Accounts = nil
		if !s.Ended.IsZero() || !c.channels[k.ChannelRef].Stage.Collecting() {
			continue
		}
		out.Subscriptions = append(out.Subscriptions, s)
	}
	for _, a := range inOrder(c.accounts, group, func(k model.AccountRef) []string { return []string{k.Group, k.Account} }) {
		s := catalogue.StagingStatistics{Account: a}
		for id, e := range c.staging {
			if id.account == a && e.published == nil {
				s.Files++
				s.Bytes += id.fp.Length
				if u := e.updated.Truncate(time.Millisecond); s.Oldest.IsZero() || u.Before(s.Oldest) {
					s.Oldest = u
				}
			}
		}
		if s.Files > 0 {
			out.Staging = append(out.Staging, s)
		}
		var expires time.Time
		for _, k := range c.credentials {
			if k.Account == a && k.Certificate != nil {
				expires = later(expires, k.Certificate.Expires)
			}
		}
		if !expires.IsZero() {
			out.Certificates = append(out.Certificates, catalogue.CertificateExpiry{Account: a, Expires: expires})
		}
	}
	for fp, b := range c.blobs {
		if b.damaged {
			out.Damaged++
		}
		out.HeldBytes += fp.Length
		if group == "" && c.giveable(fp, func(m *message) bool { return c.unmissed(m, now) }) {
			out.Reclaimable += fp.Length
		} else if group == "" && c.giveable(fp, func(m *message) bool { return c.unguarded(m, now) }) {
			out.ReclaimableAtLoss += fp.Length
		}
	}
	return out, nil
}
