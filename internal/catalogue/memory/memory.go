// Package memory keeps the catalogue in memory. It exists for testing, and as
// a check that the catalogue.Catalogue interface does not assume a database.
package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

type stagingID struct {
	account model.AccountRef
	fp      model.Fingerprint
}

type staged struct {
	order     int
	name      string
	uploaded  bool
	updated   time.Time
	expires   time.Time
	published []*message // nil until published
}

type message struct {
	id, name, description string
	publisher             model.PublisherRef
	account               model.AccountRef
	uploaded              bool
	fp                    model.Fingerprint
	at                    time.Time
}

type delivery struct {
	m            *message
	acknowledged bool
	fetched      time.Time
}

type subscription struct {
	accounts   []model.AccountRef
	deliveries []*delivery
}

type secret struct {
	account model.AccountRef
	hash    [32]byte
}

// Catalogue is a catalogue.Catalogue.
type Catalogue struct {
	mu            sync.Mutex
	groups        map[string]bool
	accounts      map[model.AccountRef]bool
	secrets       map[secret]bool
	channels      map[model.ChannelRef]bool
	publishers    map[model.PublisherRef][]model.AccountRef
	subscriptions map[model.SubscriptionRef]*subscription
	blobs         map[model.Fingerprint]content.Key
	staging       map[stagingID]*staged
	messages      []*message
	order         int
}

var _ catalogue.Catalogue = (*Catalogue)(nil)

// New returns an empty catalogue.
func New() *Catalogue {
	return &Catalogue{
		groups:        map[string]bool{},
		accounts:      map[model.AccountRef]bool{},
		secrets:       map[secret]bool{},
		channels:      map[model.ChannelRef]bool{},
		publishers:    map[model.PublisherRef][]model.AccountRef{},
		subscriptions: map[model.SubscriptionRef]*subscription{},
		blobs:         map[model.Fingerprint]content.Key{},
		staging:       map[stagingID]*staged{},
	}
}

func (c *Catalogue) lock() func() { c.mu.Lock(); return c.mu.Unlock }

func (c *Catalogue) Close() error { return nil }

func need(ok bool, what string, name any) error {
	if !ok {
		return fmt.Errorf("%w: %s %s", model.ErrNotFound, what, name)
	}
	return nil
}

func add[K comparable, V any](m map[K]V, k K, v V) error {
	if _, ok := m[k]; ok {
		return fmt.Errorf("%w: %v", model.ErrExists, k)
	}
	m[k] = v
	return nil
}

func (c *Catalogue) CreateGroup(_ context.Context, g catalogue.Group) error {
	if err := g.Check(); err != nil {
		return err
	}
	defer c.lock()()
	return add(c.groups, g.Name, true)
}

func (c *Catalogue) CreateAccount(_ context.Context, a catalogue.Account) error {
	if err := a.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if err := need(c.groups[a.Group], "group", a.Group); err != nil {
		return err
	}
	return add(c.accounts, a.AccountRef, true)
}

func (c *Catalogue) CreateChannel(_ context.Context, ch catalogue.Channel) error {
	if err := ch.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if err := need(c.groups[ch.Group], "group", ch.Group); err != nil {
		return err
	}
	return add(c.channels, ch.ChannelRef, true)
}

func (c *Catalogue) checkRelation(ch model.ChannelRef, accounts []model.AccountRef) error {
	if err := need(c.channels[ch], "channel", ch); err != nil {
		return err
	}
	for _, a := range accounts {
		if err := need(c.accounts[a], "account", a); err != nil {
			return err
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
	return add(c.publishers, p.PublisherRef, slices.Clone(p.Accounts))
}

func (c *Catalogue) CreateSubscription(_ context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if err := c.checkRelation(s.ChannelRef, s.Accounts); err != nil {
		return err
	}
	return add(c.subscriptions, s.SubscriptionRef, &subscription{accounts: slices.Clone(s.Accounts)})
}

func (c *Catalogue) CreateSecret(_ context.Context, s catalogue.Secret) error {
	defer c.lock()()
	if err := need(c.accounts[s.Account], "account", s.Account); err != nil {
		return err
	}
	c.secrets[secret{s.Account, s.Hash}] = true
	return nil
}

func (c *Catalogue) Authenticate(_ context.Context, a model.AccountRef, hash [32]byte) error {
	defer c.lock()()
	if !c.secrets[secret{a, hash}] {
		return model.ErrBadSecret
	}
	return nil
}

func (c *Catalogue) IsPublisher(_ context.Context, a model.AccountRef) (bool, error) {
	defer c.lock()()
	if err := need(c.accounts[a], "account", a); err != nil {
		return false, err
	}
	for _, accounts := range c.publishers {
		if slices.Contains(accounts, a) {
			return true, nil
		}
	}
	return false, nil
}

func (c *Catalogue) stage(r catalogue.StageRequest, uploaded bool) {
	id := stagingID{r.Account, r.Fingerprint}
	s := c.staging[id]
	if s == nil || s.published != nil {
		c.order++
		s = &staged{order: c.order}
		c.staging[id] = s
	}
	s.name, s.updated, s.expires, s.uploaded = r.Name, r.At, r.Expires, s.uploaded || uploaded
}

func (c *Catalogue) Stage(_ context.Context, r catalogue.StageRequest, key content.Key) (content.Key, error) {
	if err := r.Check(); err != nil {
		return "", err
	}
	if fp, err := key.Fingerprint(); err != nil {
		return "", err
	} else if fp != r.Fingerprint {
		return "", fmt.Errorf("%w: key %q is for another file", model.ErrInvalid, key)
	}
	defer c.lock()()
	if err := need(c.accounts[r.Account], "account", r.Account); err != nil {
		return "", err
	}
	c.stage(r, true)
	if _, ok := c.blobs[r.Fingerprint]; ok {
		return key, nil
	}
	c.blobs[r.Fingerprint] = key
	return "", nil
}

func (c *Catalogue) StageHeld(_ context.Context, r catalogue.StageRequest, s catalogue.Shortcut) (bool, error) {
	if err := r.Check(); err != nil {
		return false, err
	}
	defer c.lock()()
	held, own, err := c.isHeld(r.Account, r.Fingerprint, s)
	if held {
		c.stage(r, own)
	}
	return held, err
}

func (c *Catalogue) IsHeld(_ context.Context, a model.AccountRef, fp model.Fingerprint, s catalogue.Shortcut) (bool, error) {
	defer c.lock()()
	held, _, err := c.isHeld(a, fp, s)
	return held, err
}

func (c *Catalogue) isHeld(a model.AccountRef, fp model.Fingerprint, s catalogue.Shortcut) (held, own bool, err error) {
	if err := need(c.accounts[a], "account", a); err != nil {
		return false, false, err
	}
	if _, ok := c.blobs[fp]; !ok {
		return false, false, nil
	}
	var waiting, group bool
	for id, e := range c.staging {
		if id.fp == fp {
			own = own || id.account == a && e.uploaded
			waiting = waiting || id.account == a && e.published == nil
			group = group || id.account.Group == a.Group
		}
	}
	for _, m := range c.messages {
		if m.fp == fp {
			own = own || m.account == a && m.uploaded
			group = group || m.publisher.Group == a.Group
		}
	}
	return waiting || s == catalogue.ShortcutServer || s == catalogue.ShortcutGroup && (own || group), own, nil
}

func (c *Catalogue) Staged(_ context.Context, a model.AccountRef) ([]catalogue.StagedFile, error) {
	defer c.lock()()
	if err := need(c.accounts[a], "account", a); err != nil {
		return nil, err
	}
	var ids []stagingID
	for id := range c.staging {
		if id.account == a {
			ids = append(ids, id)
		}
	}
	slices.SortFunc(ids, func(x, y stagingID) int { return cmp.Compare(c.staging[x].order, c.staging[y].order) })
	var out []catalogue.StagedFile
	for _, id := range ids {
		s := c.staging[id]
		out = append(out, catalogue.StagedFile{Fingerprint: id.fp, Name: s.name, Updated: s.updated.Truncate(time.Millisecond), Expires: s.expires.Truncate(time.Millisecond), Published: s.published != nil})
	}
	return out, nil
}

func (c *Catalogue) Unstage(_ context.Context, a model.AccountRef, fp model.Fingerprint) error {
	defer c.lock()()
	if err := need(c.accounts[a], "account", a); err != nil {
		return err
	}
	id := stagingID{a, fp}
	if s := c.staging[id]; s == nil || s.published != nil {
		return need(false, "staged file", fp)
	}
	delete(c.staging, id)
	return nil
}

func (c *Catalogue) Publish(_ context.Context, r catalogue.PublishRequest) (catalogue.Publication, error) {
	if err := r.Check(); err != nil {
		return catalogue.Publication{}, err
	}
	defer c.lock()()
	if err := need(c.accounts[r.Account], "account", r.Account); err != nil {
		return catalogue.Publication{}, err
	}
	s := c.staging[stagingID{r.Account, r.Fingerprint}]
	if s == nil {
		return catalogue.Publication{}, need(false, "staged file", r.Fingerprint)
	}
	name := cmp.Or(r.Name, s.name, r.Fingerprint.String())
	result := func(m *message) catalogue.Published {
		return catalogue.Published{Channel: m.publisher.ChannelRef, Message: m.id, Name: m.name}
	}
	var out []catalogue.Published

	if s.published != nil {
		for _, t := range r.Targets {
			i := slices.IndexFunc(s.published, func(m *message) bool {
				return m.publisher.ChannelRef == t.Channel && (t.Publisher == "" || t.Publisher == m.publisher.Publisher) &&
					m.name == name && m.description == r.Description
			})
			if i < 0 || len(s.published) != len(r.Targets) {
				return catalogue.Publication{}, model.ErrPublishedDifferently
			}
			out = append(out, result(s.published[i]))
		}
		return catalogue.Publication{Messages: out, Repeated: true}, nil
	}

	// Work everything out before changing anything.
	var ms []*message
	for _, t := range r.Targets {
		if err := need(c.channels[t.Channel], "channel", t.Channel); err != nil {
			return catalogue.Publication{}, err
		}
		var found []model.PublisherRef
		for p, accounts := range c.publishers {
			if p.ChannelRef == t.Channel && (t.Publisher == "" || t.Publisher == p.Publisher) && slices.Contains(accounts, r.Account) {
				found = append(found, p)
			}
		}
		if len(found) == 0 {
			return catalogue.Publication{}, fmt.Errorf("%w: %s", model.ErrNotPublisher, t.Channel)
		} else if len(found) > 1 {
			return catalogue.Publication{}, fmt.Errorf("%w: %s", model.ErrAmbiguousPublisher, t.Channel)
		}
		ms = append(ms, &message{id: catalogue.NewID(r.At), name: name, description: r.Description, publisher: found[0],
			account: r.Account, uploaded: s.uploaded, fp: r.Fingerprint, at: r.At.Truncate(time.Millisecond)})
	}
	for _, m := range ms {
		for ref, sub := range c.subscriptions {
			if ref.ChannelRef == m.publisher.ChannelRef {
				sub.deliveries = append(sub.deliveries, &delivery{m: m})
			}
		}
		out = append(out, result(m))
	}
	c.messages = append(c.messages, ms...)
	s.published, s.updated, s.expires = ms, r.At, r.RememberUntil
	return catalogue.Publication{Messages: out}, nil
}

func (c *Catalogue) find(by model.AccountRef, ref model.SubscriptionRef) (*subscription, error) {
	s := c.subscriptions[ref]
	if err := need(c.accounts[by], "account", by); err != nil {
		return nil, err
	} else if err := need(s != nil, "subscription", ref); err != nil {
		return nil, err
	} else if !slices.Contains(s.accounts, by) {
		return nil, fmt.Errorf("%w: %s", model.ErrNotSubscriber, ref)
	}
	return s, nil
}

func (c *Catalogue) Pending(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, limit int) ([]catalogue.Pending, error) {
	defer c.lock()()
	s, err := c.find(by, ref)
	if err != nil {
		return nil, err
	}
	var out []catalogue.Pending
	for _, d := range s.deliveries {
		if !d.acknowledged && len(out) < limit {
			out = append(out, c.pending(d))
		}
	}
	return out, nil
}

func (c *Catalogue) pending(d *delivery) catalogue.Pending {
	return catalogue.Pending{Message: d.m.id, Fingerprint: d.m.fp, Name: d.m.name, Description: d.m.description,
		Publisher: d.m.publisher.Publisher, Published: d.m.at, Fetched: d.fetched, Content: c.blobs[d.m.fp]}
}

func (c *Catalogue) Fetch(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, id string, at time.Time) (catalogue.Pending, error) {
	defer c.lock()()
	s, err := c.find(by, ref)
	if err != nil {
		return catalogue.Pending{}, err
	}
	i := slices.IndexFunc(s.deliveries, func(d *delivery) bool { return d.m.id == id })
	if i < 0 {
		return catalogue.Pending{}, need(false, "message", id)
	}
	s.deliveries[i].fetched = at.Truncate(time.Millisecond)
	return c.pending(s.deliveries[i]), nil
}

func (c *Catalogue) Acknowledge(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, id string, fp model.Fingerprint, _ time.Time) error {
	defer c.lock()()
	s, err := c.find(by, ref)
	if err != nil {
		return err
	}
	i := slices.IndexFunc(s.deliveries, func(d *delivery) bool { return d.m.id == id })
	if i < 0 {
		return need(false, "message", id)
	}
	if s.deliveries[i].m.fp != fp {
		return model.ErrMismatch
	}
	s.deliveries[i].acknowledged = true
	return nil
}

func (c *Catalogue) ExpireStaging(_ context.Context, now time.Time) (int, error) {
	defer c.lock()()
	n := 0
	for id, s := range c.staging {
		if s.expires.UnixMilli() <= now.UnixMilli() {
			if s.published == nil {
				n++
			}
			delete(c.staging, id)
		}
	}
	return n, nil
}

func (c *Catalogue) TakeGarbage(_ context.Context, limit int) ([]content.Key, error) {
	defer c.lock()()
	needed := map[model.Fingerprint]bool{}
	for id, s := range c.staging {
		if s.published == nil {
			needed[id.fp] = true
		}
	}
	for _, m := range c.messages {
		needed[m.fp] = true
	}
	var out []content.Key
	for fp, k := range c.blobs {
		if !needed[fp] && len(out) < limit {
			out = append(out, k)
			delete(c.blobs, fp)
		}
	}
	return out, nil
}

func (c *Catalogue) Forgotten(_ context.Context, keys []content.Key) ([]content.Key, error) {
	defer c.lock()()
	known := map[content.Key]bool{}
	for _, k := range c.blobs {
		known[k] = true
	}
	return slices.DeleteFunc(slices.Clone(keys), func(k content.Key) bool { return known[k] }), nil
}
