package memory

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// clip gives times the precision that the interface promises.
func clip(c catalogue.Created) catalogue.Created {
	c.At = c.At.Truncate(time.Millisecond)
	return c
}

func sorted(refs []model.AccountRef) []model.AccountRef {
	refs = slices.Clone(refs)
	slices.SortFunc(refs, func(a, b model.AccountRef) int {
		return cmp.Or(cmp.Compare(a.Group, b.Group), cmp.Compare(a.Account, b.Account))
	})
	return refs
}

func add[K comparable, V any](m map[K]*V, k K, v V) error {
	if m[k] != nil {
		return fmt.Errorf("%w: %v", model.ErrExists, k)
	}
	m[k] = &v
	return nil
}

func get[K comparable, V any](m map[K]*V, k K, what string) (*V, error) {
	if m[k] == nil {
		return nil, need(false, what, k)
	}
	return m[k], nil
}

// list returns the records for which name gives a name after p.After.
func list[K comparable, V any](m map[K]*V, p catalogue.Page, name func(K) (string, bool)) (out []V) {
	names := map[string]K{}
	for k := range m {
		if n, ok := name(k); ok && n > p.After {
			names[n] = k
		}
	}
	for _, n := range slices.Sorted(maps.Keys(names)) {
		if len(out) < p.Limit {
			out = append(out, *m[names[n]])
		}
	}
	return out
}

// next checks the version of a record that is about to be replaced, and returns
// that of its replacement.
func next(have, given int64) (int64, error) {
	if have != given {
		return 0, model.ErrStale
	}
	return have + 1, nil
}

func (c *Catalogue) CreateGroup(_ context.Context, g catalogue.Group) error {
	if err := g.Check(); err != nil {
		return err
	}
	defer c.lock()()
	g.Created, g.Version = clip(g.Created), 1
	return c.added(add(c.groups, g.Name, g), g.Creation())
}

func (c *Catalogue) GetGroup(_ context.Context, name string) (catalogue.Group, error) {
	defer c.lock()()
	g, err := get(c.groups, name, "group")
	if err != nil {
		return catalogue.Group{}, err
	}
	return *g, nil
}

func (c *Catalogue) ListGroups(_ context.Context, p catalogue.Page) ([]catalogue.Group, error) {
	defer c.lock()()
	return list(c.groups, p, func(k string) (string, bool) { return k, true }), nil
}

func (c *Catalogue) UpdateGroup(_ context.Context, g catalogue.Group, by catalogue.Created) error {
	if err := g.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.groups, g.Name, "group")
	if err != nil {
		return err
	}
	g.Created = old.Created
	if g.Version, err = next(old.Version, g.Version); err == nil {
		c.changed(nil, g.Change(*old, by))
		*old = g
	}
	return err
}

func (c *Catalogue) CreateAccount(_ context.Context, a catalogue.Account) error {
	if err := a.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if _, err := get(c.groups, a.Group, "group"); err != nil {
		return err
	}
	a.Created, a.Version, a.Administrator = clip(a.Created), 1, false
	a.BelievedFrom = append([]string(nil), a.BelievedFrom...) // which is nil if there are none
	a.LastSeen = time.Time{}
	return c.added(add(c.accounts, a.AccountRef, a), a.Creation())
}

func (c *Catalogue) GetAccount(_ context.Context, r model.AccountRef) (catalogue.Account, error) {
	defer c.lock()()
	a, err := get(c.accounts, r, "account")
	if err != nil {
		return catalogue.Account{}, err
	}
	return *a, nil
}

func (c *Catalogue) ListAccounts(_ context.Context, group string, p catalogue.Page) ([]catalogue.Account, error) {
	defer c.lock()()
	if _, err := get(c.groups, group, "group"); err != nil {
		return nil, err
	}
	return list(c.accounts, p, func(k model.AccountRef) (string, bool) { return k.Account, k.Group == group }), nil
}

func (c *Catalogue) UpdateAccount(_ context.Context, a catalogue.Account, by catalogue.Created) error {
	if err := a.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.accounts, a.AccountRef, "account")
	if err != nil {
		return err
	}
	a.Created, a.Administrator, a.LastSeen = old.Created, old.Administrator, old.LastSeen
	a.BelievedFrom = append([]string(nil), a.BelievedFrom...)
	if a.Version, err = next(old.Version, a.Version); err != nil {
		return err
	}
	others := false
	for ref, x := range c.accounts {
		others = others || ref != a.AccountRef && x.Administrator && !x.Disabled
	}
	if a.Administrator && a.Disabled && !others {
		return model.ErrLastAdministrator
	}
	c.changed(nil, a.Change(*old, by))
	*old = a
	if a.Kind != catalogue.Person {
		delete(c.passwords, a.AccountRef)
	}
	if a.Disabled || a.Kind != catalogue.Person {
		c.endSessions(func(_ [32]byte, s *session) bool { return s.Account == a.AccountRef })
	}
	return nil
}

func (c *Catalogue) Roles(_ context.Context, r model.AccountRef) ([]catalogue.Role, error) {
	defer c.lock()()
	if _, err := get(c.accounts, r, "account"); err != nil {
		return nil, err
	}
	roles := map[catalogue.Role]bool{}
	for _, g := range c.grants {
		if g.Account == r {
			roles[catalogue.Role{Role: g.Role, On: g.Group}] = true
		}
	}
	for _, p := range c.publishers {
		if slices.Contains(p.Accounts, r) && p.Ended.IsZero() {
			roles[catalogue.Role{Role: "publisher", On: p.ChannelRef.String()}] = true
		}
	}
	for _, s := range c.subscriptions {
		if slices.Contains(s.Accounts, r) && s.Ended.IsZero() {
			roles[catalogue.Role{Role: "subscriber", On: s.String()}] = true
		}
	}
	return slices.SortedFunc(maps.Keys(roles), func(a, b catalogue.Role) int {
		return cmp.Or(cmp.Compare(a.Role, b.Role), cmp.Compare(a.On, b.On))
	}), nil
}

func (c *Catalogue) IsPublisher(_ context.Context, r model.AccountRef) (bool, error) {
	defer c.lock()()
	if _, err := get(c.accounts, r, "account"); err != nil {
		return false, err
	}
	for _, p := range c.publishers {
		if slices.Contains(p.Accounts, r) && p.Ended.IsZero() {
			return true, nil
		}
	}
	return false, nil
}

func (c *Catalogue) CreateChannel(_ context.Context, ch catalogue.Channel) error {
	ch.Stage = cmp.Or(ch.Stage, catalogue.Active)
	if err := ch.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if _, err := get(c.groups, ch.Group, "group"); err != nil {
		return err
	}
	ch.Created, ch.Version, ch.Withdrawals, ch.Published = clip(ch.Created), 1, 0, 0
	return c.added(add(c.channels, ch.ChannelRef, ch), ch.Creation())
}

func (c *Catalogue) withReaders(ch catalogue.Channel) catalogue.Channel {
	ch.Readers = 0
	for ref, s := range c.subscriptions {
		if ref.ChannelRef == ch.ChannelRef && s.Ended.IsZero() && !s.Courtesy {
			ch.Readers++
		}
	}
	return ch
}

func (c *Catalogue) GetChannel(_ context.Context, r model.ChannelRef) (catalogue.Channel, error) {
	defer c.lock()()
	ch, err := get(c.channels, r, "channel")
	if err != nil {
		return catalogue.Channel{}, err
	}
	return c.withReaders(*ch), nil
}

func (c *Catalogue) ListChannels(_ context.Context, group string, p catalogue.Page) ([]catalogue.Channel, error) {
	defer c.lock()()
	if _, err := get(c.groups, group, "group"); err != nil {
		return nil, err
	}
	out := list(c.channels, p, func(k model.ChannelRef) (string, bool) { return k.Channel, k.Group == group })
	for i := range out {
		out[i] = c.withReaders(out[i])
	}
	return out, nil
}

func (c *Catalogue) UpdateChannel(_ context.Context, ch catalogue.Channel, by catalogue.Created) error {
	if err := ch.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.channels, ch.ChannelRef, "channel")
	if err != nil {
		return err
	}
	ch.Created, ch.Withdrawals, ch.Published = old.Created, old.Withdrawals, old.Published
	if ch.Version, err = next(old.Version, ch.Version); err != nil {
		return err
	}
	c.changed(&catalogue.Subject{Channel: ch.ChannelRef}, ch.Change(*old, by))
	*old = ch
	if !ch.Stage.Collecting() {
		for ref, s := range c.subscriptions {
			if ref.ChannelRef == ch.ChannelRef {
				s.cancel(by.At, func(*delivery) bool { return true })
			}
		}
	}
	return nil
}

func (c *Catalogue) checkRelation(ch model.ChannelRef, accounts []model.AccountRef) error {
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return err
	}
	for _, a := range accounts {
		if _, err := get(c.accounts, a, "account"); err != nil {
			return model.AtField("accounts", err)
		}
	}
	return nil
}

func (c *Catalogue) CreatePublisher(_ context.Context, p catalogue.Publisher) error {
	if err := p.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if err := c.checkRelation(p.ChannelRef, p.Accounts); err != nil {
		return err
	}
	if err := c.allows(p.ChannelRef, catalogue.Stage.Publishing); err != nil {
		return err
	}
	p.Ended = time.Time{}
	p.Created, p.Version, p.Accounts = clip(p.Created), 1, sorted(p.Accounts)
	p.LastPublished, p.Messages, p.Bytes = time.Time{}, 0, 0
	return c.added(add(c.publishers, p.PublisherRef, p), p.Creation())
}

func (c *Catalogue) GetPublisher(_ context.Context, r model.PublisherRef) (catalogue.Publisher, error) {
	defer c.lock()()
	p, err := get(c.publishers, r, "publisher")
	if err != nil {
		return catalogue.Publisher{}, err
	}
	return c.withStage(*p), nil
}

func (c *Catalogue) ListPublishers(_ context.Context, ch model.ChannelRef, p catalogue.Page) ([]catalogue.Publisher, error) {
	defer c.lock()()
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return nil, err
	}
	out := list(c.publishers, p, func(k model.PublisherRef) (string, bool) { return k.Publisher, k.ChannelRef == ch })
	for i := range out {
		out[i] = c.withStage(out[i])
	}
	return out, nil
}

func (c *Catalogue) UpdatePublisher(_ context.Context, p catalogue.Publisher, by catalogue.Created) error {
	if err := p.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.publishers, p.PublisherRef, "publisher")
	if err != nil {
		return err
	}
	if !old.Ended.IsZero() {
		return ended("publisher", p.PublisherRef)
	}
	p.Ended = time.Time{}
	if err := c.checkRelation(p.ChannelRef, p.Accounts); err != nil {
		return err
	}
	p.Created, p.Accounts = old.Created, sorted(p.Accounts)
	p.LastPublished, p.Messages, p.Bytes = old.LastPublished, old.Messages, old.Bytes
	if p.Version, err = next(old.Version, p.Version); err == nil {
		c.changed(&catalogue.Subject{Channel: p.ChannelRef, Publisher: p.Publisher}, p.Change(*old, by))
		*old = p
	}
	return err
}

func (c *Catalogue) CreateSubscription(_ context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if err := c.checkRelation(s.ChannelRef, s.Accounts); err != nil {
		return err
	}
	if err := c.allows(s.ChannelRef, catalogue.Stage.Publishing); err != nil {
		return err
	}
	s.Ended = time.Time{}
	s.Created, s.Version, s.Accounts = clip(s.Created), 1, sorted(s.Accounts)
	s.Activity, s.SilencedUntil = catalogue.Activity{}, time.Time{}
	var owed []*delivery
	if s.Earlier && !s.Courtesy {
		for _, m := range c.messages {
			if m.publisher.ChannelRef == s.ChannelRef && !m.done {
				owed = append(owed, &delivery{m: m, state: catalogue.Waiting})
			}
		}
	}
	s.Backlog = catalogue.Backlog{Messages: int64(len(owed))} // only for the event; it is worked out each time
	return c.added(add(c.subscriptions, s.SubscriptionRef, subscription{Subscription: s, deliveries: owed}), s.Creation())
}

// complete fills in what is worked out from elsewhere.
func (c *Catalogue) complete(s *subscription) catalogue.Subscription {
	out := s.Subscription
	out.Retention = c.channels[s.ChannelRef].Retention
	out.Backlog = catalogue.Backlog{}
	b := &out.Backlog
	earlier := func(t *time.Time, u time.Time) {
		if t.IsZero() || u.Before(*t) {
			*t = u
		}
	}
	for _, d := range s.deliveries {
		if !d.owed() {
			continue
		}
		b.Messages++
		b.Bytes += d.m.fp.Length
		earlier(&b.Oldest, d.m.at)
		if w := d.current(); w != nil {
			b.Claimed++
			earlier(&b.OldestClaim, w.at)
		} else {
			earlier(&b.Since, d.since())
		}
	}
	return out
}

func (c *Catalogue) GetSubscription(_ context.Context, r model.SubscriptionRef) (catalogue.Subscription, error) {
	defer c.lock()()
	s, err := get(c.subscriptions, r, "subscription")
	if err != nil {
		return catalogue.Subscription{}, err
	}
	return c.complete(s), nil
}

func (c *Catalogue) ListSubscriptions(_ context.Context, ch model.ChannelRef, p catalogue.Page) (out []catalogue.Subscription, err error) {
	defer c.lock()()
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return nil, err
	}
	for _, s := range list(c.subscriptions, p, func(k model.SubscriptionRef) (string, bool) { return k.Subscription, k.ChannelRef == ch }) {
		out = append(out, c.complete(&s))
	}
	return out, nil
}

func (c *Catalogue) UpdateSubscription(_ context.Context, s catalogue.Subscription, by catalogue.Created) error {
	if err := s.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.subscriptions, s.SubscriptionRef, "subscription")
	if err != nil {
		return err
	}
	if !old.Ended.IsZero() {
		return ended("subscription", s.SubscriptionRef)
	}
	s.Ended = time.Time{}
	if err := s.CanFollow(old.Subscription); err != nil {
		return err
	}
	if err := c.checkRelation(s.ChannelRef, s.Accounts); err != nil {
		return err
	}
	s.Created, s.Accounts = old.Created, sorted(s.Accounts)
	s.Activity, s.SilencedUntil = old.Activity, old.SilencedUntil
	if s.Version, err = next(old.Version, s.Version); err == nil {
		c.changed(&catalogue.Subject{Channel: s.ChannelRef, Subscription: s.Subscription}, s.Change(old.Subscription, by))
		old.Subscription = s
	}
	return err
}
