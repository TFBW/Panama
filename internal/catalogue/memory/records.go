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
	return add(c.groups, g.Name, g)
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

func (c *Catalogue) UpdateGroup(_ context.Context, g catalogue.Group) error {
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
	return add(c.accounts, a.AccountRef, a)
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

func (c *Catalogue) UpdateAccount(_ context.Context, a catalogue.Account) error {
	if err := a.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.accounts, a.AccountRef, "account")
	if err != nil {
		return err
	}
	a.Created, a.Administrator = old.Created, old.Administrator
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
	*old = a
	return nil
}

func (c *Catalogue) MakeAdministrator(_ context.Context, r model.AccountRef) error {
	defer c.lock()()
	a, err := get(c.accounts, r, "account")
	if err == nil && !a.Administrator {
		a.Administrator = true
		a.Version++
	}
	return err
}

func (c *Catalogue) Roles(_ context.Context, r model.AccountRef) ([]catalogue.Role, error) {
	defer c.lock()()
	if _, err := get(c.accounts, r, "account"); err != nil {
		return nil, err
	}
	roles := map[catalogue.Role]bool{}
	for _, p := range c.publishers {
		if slices.Contains(p.Accounts, r) {
			roles[catalogue.Role{Role: "publisher", On: p.ChannelRef.String()}] = true
		}
	}
	for _, s := range c.subscriptions {
		if slices.Contains(s.Accounts, r) {
			roles[catalogue.Role{Role: "subscriber", On: s.String()}] = true
		}
	}
	return slices.SortedFunc(maps.Keys(roles), func(a, b catalogue.Role) int {
		return cmp.Or(cmp.Compare(a.Role, b.Role), cmp.Compare(a.On, b.On))
	}), nil
}

func (c *Catalogue) CreateSecret(_ context.Context, s catalogue.Secret) error {
	defer c.lock()()
	if _, err := get(c.accounts, s.Account, "account"); err != nil {
		return err
	}
	s.Created = clip(s.Created)
	c.secrets = append(c.secrets, s)
	return nil
}

func (c *Catalogue) ListSecrets(_ context.Context, r model.AccountRef) (out []catalogue.Secret, err error) {
	defer c.lock()()
	if _, err := get(c.accounts, r, "account"); err != nil {
		return nil, err
	}
	for _, s := range c.secrets {
		if s.Account == r {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b catalogue.Secret) int { return a.Created.At.Compare(b.Created.At) })
	return out, nil
}

func (c *Catalogue) RevokeSecret(_ context.Context, r model.AccountRef, id string) error {
	defer c.lock()()
	i := slices.IndexFunc(c.secrets, func(s catalogue.Secret) bool { return s.Account == r && s.ID == id })
	if i < 0 {
		return need(false, "secret", id)
	}
	c.secrets = slices.Delete(c.secrets, i, i+1)
	return nil
}

func (c *Catalogue) Authenticate(_ context.Context, r model.AccountRef, hash [32]byte) (catalogue.Account, error) {
	defer c.lock()()
	ok := slices.ContainsFunc(c.secrets, func(s catalogue.Secret) bool { return s.Account == r && s.Hash == hash })
	if !ok || c.accounts[r].Disabled {
		return catalogue.Account{}, model.ErrBadSecret
	}
	return *c.accounts[r], nil
}

func (c *Catalogue) IsPublisher(_ context.Context, r model.AccountRef) (bool, error) {
	defer c.lock()()
	if _, err := get(c.accounts, r, "account"); err != nil {
		return false, err
	}
	for _, p := range c.publishers {
		if slices.Contains(p.Accounts, r) {
			return true, nil
		}
	}
	return false, nil
}

func (c *Catalogue) CreateChannel(_ context.Context, ch catalogue.Channel) error {
	if err := ch.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if _, err := get(c.groups, ch.Group, "group"); err != nil {
		return err
	}
	ch.Created, ch.Version = clip(ch.Created), 1
	return add(c.channels, ch.ChannelRef, ch)
}

func (c *Catalogue) withReaders(ch catalogue.Channel) catalogue.Channel {
	ch.Readers = 0
	for ref := range c.subscriptions {
		if ref.ChannelRef == ch.ChannelRef {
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

func (c *Catalogue) UpdateChannel(_ context.Context, ch catalogue.Channel) error {
	if err := ch.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.channels, ch.ChannelRef, "channel")
	if err != nil {
		return err
	}
	ch.Created = old.Created
	if ch.Version, err = next(old.Version, ch.Version); err == nil {
		*old = ch
	}
	return err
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
	p.Created, p.Version, p.Accounts = clip(p.Created), 1, sorted(p.Accounts)
	return add(c.publishers, p.PublisherRef, p)
}

func (c *Catalogue) GetPublisher(_ context.Context, r model.PublisherRef) (catalogue.Publisher, error) {
	defer c.lock()()
	p, err := get(c.publishers, r, "publisher")
	if err != nil {
		return catalogue.Publisher{}, err
	}
	return *p, nil
}

func (c *Catalogue) ListPublishers(_ context.Context, ch model.ChannelRef, p catalogue.Page) ([]catalogue.Publisher, error) {
	defer c.lock()()
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return nil, err
	}
	return list(c.publishers, p, func(k model.PublisherRef) (string, bool) { return k.Publisher, k.ChannelRef == ch }), nil
}

func (c *Catalogue) UpdatePublisher(_ context.Context, p catalogue.Publisher) error {
	if err := p.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.publishers, p.PublisherRef, "publisher")
	if err != nil {
		return err
	}
	if err := c.checkRelation(p.ChannelRef, p.Accounts); err != nil {
		return err
	}
	p.Created, p.Accounts = old.Created, sorted(p.Accounts)
	if p.Version, err = next(old.Version, p.Version); err == nil {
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
	s.Created, s.Version, s.Accounts = clip(s.Created), 1, sorted(s.Accounts)
	return add(c.subscriptions, s.SubscriptionRef, subscription{Subscription: s})
}

func (s subscription) withBacklog() catalogue.Subscription {
	out := s.Subscription
	out.Backlog = catalogue.Backlog{}
	for _, d := range s.deliveries {
		if !d.acknowledged {
			if b := &out.Backlog; b.Messages == 0 || d.m.at.Before(b.Oldest) {
				b.Oldest = d.m.at
			}
			out.Backlog.Messages++
			if d.current() != nil {
				out.Backlog.Claimed++
			}
			out.Backlog.Bytes += d.m.fp.Length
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
	return s.withBacklog(), nil
}

func (c *Catalogue) ListSubscriptions(_ context.Context, ch model.ChannelRef, p catalogue.Page) (out []catalogue.Subscription, err error) {
	defer c.lock()()
	if _, err := get(c.channels, ch, "channel"); err != nil {
		return nil, err
	}
	for _, s := range list(c.subscriptions, p, func(k model.SubscriptionRef) (string, bool) { return k.Subscription, k.ChannelRef == ch }) {
		out = append(out, s.withBacklog())
	}
	return out, nil
}

func (c *Catalogue) UpdateSubscription(_ context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	defer c.lock()()
	old, err := get(c.subscriptions, s.SubscriptionRef, "subscription")
	if err != nil {
		return err
	}
	if err := c.checkRelation(s.ChannelRef, s.Accounts); err != nil {
		return err
	}
	s.Created, s.Accounts = old.Created, sorted(s.Accounts)
	if s.Version, err = next(old.Version, s.Version); err == nil {
		old.Subscription = s
	}
	return err
}
