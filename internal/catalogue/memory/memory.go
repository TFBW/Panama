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
	done                  bool // its content was given up
	withdrawal            catalogue.Withdrawal
}

type delivery struct {
	m       *message
	state   catalogue.State // but Waiting even while it is claimed
	settled time.Time       // zero until it is
	claims  []*claim
	first   time.Time // when it was fetched
	fetched time.Time // when it was last

	requeued time.Time
}

// waiting reports whether anyone could collect it now.
func (d *delivery) waiting() bool { return d.owed() && d.current() == nil }

func (d *delivery) owed() bool { return d.settled.IsZero() }

// settle ends a delivery, and whatever claim there is on it.
func (d *delivery) settle(state catalogue.State, at time.Time) {
	if w := d.current(); w != nil {
		w.ended, w.outcome = true, state
	}
	d.state, d.settled = state, at.Truncate(time.Millisecond)
}

// since is when its minimum retention started.
func (d *delivery) since() time.Time {
	if w := d.current(); w != nil {
		return w.at
	}
	if d.requeued.IsZero() {
		return d.m.at
	}
	return d.requeued
}

type blob struct {
	key     content.Key
	checked time.Time
	damaged bool
}

type note struct {
	about catalogue.Subject
	catalogue.Note
}

type claim struct {
	id, worker   string
	account      model.AccountRef
	subscription model.SubscriptionRef
	at           time.Time
	d            *delivery
	ended        bool
	outcome      catalogue.State // empty if it was queued again
}

// current returns the claim on a message that has not ended, or nil.
func (d *delivery) current() *claim {
	if n := len(d.claims); n > 0 && !d.claims[n-1].ended {
		return d.claims[n-1]
	}
	return nil
}

type subscription struct {
	catalogue.Subscription
	deliveries []*delivery
}

// Catalogue is a catalogue.Catalogue.
type Catalogue struct {
	mu            sync.Mutex
	groups        map[string]*catalogue.Group
	accounts      map[model.AccountRef]*catalogue.Account
	credentials   []catalogue.Credential
	passwords     map[model.AccountRef]catalogue.Password
	sessions      map[[32]byte]*session
	news          map[string]time.Time // when each certificate's expiry was recorded
	channels      map[model.ChannelRef]*catalogue.Channel
	publishers    map[model.PublisherRef]*catalogue.Publisher
	subscriptions map[model.SubscriptionRef]*subscription
	blobs         map[model.Fingerprint]*blob
	notes         []note
	clock         catalogue.Clock
	events        []catalogue.Event
	lastEvent     int
	grants        []catalogue.Grant
	announced     map[string]catalogue.Announced // by full name of a relation
	staging       map[stagingID]*staged
	messages      []*message
	order         int
	claims        []*claim // all there have ever been
}

var _ catalogue.Catalogue = (*Catalogue)(nil)

// New returns an empty catalogue.
func New() *Catalogue {
	return &Catalogue{
		groups:        map[string]*catalogue.Group{},
		accounts:      map[model.AccountRef]*catalogue.Account{},
		news:          map[string]time.Time{},
		passwords:     map[model.AccountRef]catalogue.Password{},
		sessions:      map[[32]byte]*session{},
		channels:      map[model.ChannelRef]*catalogue.Channel{},
		publishers:    map[model.PublisherRef]*catalogue.Publisher{},
		subscriptions: map[model.SubscriptionRef]*subscription{},
		blobs:         map[model.Fingerprint]*blob{},
		staging:       map[stagingID]*staged{},
		announced:     map[string]catalogue.Announced{},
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
	if err := need(c.accounts[r.Account] != nil, "account", r.Account); err != nil {
		return "", err
	}
	c.stage(r, true)
	old := c.blobs[r.Fingerprint]
	if old != nil && !old.damaged {
		return key, nil
	}
	c.blobs[r.Fingerprint] = &blob{key: key, checked: r.At.Truncate(time.Millisecond)}
	if old != nil {
		return old.key, nil
	}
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
	if err := need(c.accounts[a] != nil, "account", a); err != nil {
		return false, false, err
	}
	if b := c.blobs[fp]; b == nil || b.damaged {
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
	if err := need(c.accounts[a] != nil, "account", a); err != nil {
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
	if err := need(c.accounts[a] != nil, "account", a); err != nil {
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
	if err := need(c.accounts[r.Account] != nil, "account", r.Account); err != nil {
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
		if name != s.name {
			return catalogue.Publication{}, model.ErrPublishedDifferently
		}
		for _, t := range r.Targets {
			i := slices.IndexFunc(s.published, func(m *message) bool {
				return m.publisher.ChannelRef == t.Channel && (t.Publisher == "" || t.Publisher == m.publisher.Publisher) &&
					m.description == r.Description
			})
			if i < 0 || len(s.published) != len(r.Targets) {
				return catalogue.Publication{}, model.ErrPublishedDifferently
			}
			if m := s.published[i]; !m.withdrawal.At.IsZero() {
				return catalogue.Publication{}, fmt.Errorf("%w (message %s was withdrawn)", model.ErrPublishedDifferently, m.id)
			}
			out = append(out, result(s.published[i]))
		}
		return catalogue.Publication{Messages: out, Repeated: true}, nil
	}

	// Work everything out before changing anything.
	if c.blobs[r.Fingerprint].damaged {
		return catalogue.Publication{}, model.ErrDamaged
	}
	var ms []*message
	for _, t := range r.Targets {
		as, err := c.destination(r.Account, t)
		if err != nil {
			return catalogue.Publication{}, err
		}
		if err := c.channels[t.Channel].Admits(r.Fingerprint.Length); err != nil {
			return catalogue.Publication{}, err
		}
		final, err := c.finalName(as, name, r.At)
		if err != nil {
			return catalogue.Publication{}, err
		}
		ms = append(ms, &message{id: catalogue.NewID(r.At), name: final, description: r.Description, publisher: as,
			account: r.Account, uploaded: s.uploaded, fp: r.Fingerprint, at: r.At.Truncate(time.Millisecond)})
	}
	for _, m := range ms {
		for ref, sub := range c.subscriptions {
			if ref.ChannelRef == m.publisher.ChannelRef && sub.Ended.IsZero() && !sub.Courtesy {
				sub.deliveries = append(sub.deliveries, &delivery{m: m, state: catalogue.Waiting})
			}
		}
		p := c.publishers[m.publisher]
		p.LastPublished = later(p.LastPublished, m.at)
		p.Messages++
		c.channels[m.publisher.ChannelRef].Published++
		p.Bytes += m.fp.Length
		out = append(out, result(m))
		c.record(catalogue.PublicationEvent(result(m), r.Account, m.publisher.Publisher, m.fp.Length, r.At))
	}
	c.messages = append(c.messages, ms...)
	s.published, s.name, s.updated, s.expires = ms, name, r.At, r.RememberUntil
	return catalogue.Publication{Messages: out}, nil
}

// destination finds the publisher record that an account may use now.
func (c *Catalogue) destination(by model.AccountRef, t catalogue.Target) (as model.PublisherRef, _ error) {
	if err := need(c.channels[t.Channel] != nil, "channel", t.Channel); err != nil {
		return as, err
	}
	if err := c.allows(t.Channel, catalogue.Stage.Publishing); err != nil {
		return as, err
	}
	found, ended := 0, false
	for p, record := range c.publishers {
		if p.ChannelRef != t.Channel || t.Publisher != "" && t.Publisher != p.Publisher || !slices.Contains(record.Accounts, by) {
			continue
		}
		if !record.Ended.IsZero() {
			ended = true
			continue
		}
		as = p
		found++
	}
	switch {
	case found == 0 && ended:
		return as, fmt.Errorf("%w: you are no longer a publisher on %s", model.ErrClosed, t.Channel)
	case found == 0:
		return as, fmt.Errorf("%w: %s", model.ErrNotPublisher, t.Channel)
	case found > 1:
		return as, fmt.Errorf("%w: %s", model.ErrAmbiguousPublisher, t.Channel)
	}
	return as, nil
}

func (c *Catalogue) finalName(as model.PublisherRef, supplied string, at time.Time) (string, error) {
	ch := c.channels[as.ChannelRef]
	name, err := ch.Naming.Apply(ch.ChannelRef, catalogue.Supplied{Name: supplied, Publisher: as.Publisher, At: at, Number: ch.Published + 1})
	if err == nil && ch.Naming.Unique && slices.ContainsFunc(c.messages, func(m *message) bool {
		return m.publisher.ChannelRef == ch.ChannelRef && m.name == name && m.withdrawal.At.IsZero()
	}) {
		return "", catalogue.Taken(ch.ChannelRef, name)
	}
	return name, err
}

func (c *Catalogue) Preview(_ context.Context, by model.AccountRef, to catalogue.Target, name string, at time.Time) (string, error) {
	if err := cmp.Or(to.Check(), model.CheckName(name)); err != nil {
		return "", err
	}
	defer c.lock()()
	if err := need(c.accounts[by] != nil, "account", by); err != nil {
		return "", err
	}
	as, err := c.destination(by, to)
	if err != nil {
		return "", err
	}
	return c.finalName(as, name, at)
}

// later returns the later of two times, the second to the millisecond.
func later(a, b time.Time) time.Time {
	if b = b.Truncate(time.Millisecond); b.After(a) {
		return b
	}
	return a
}

func settled(state catalogue.State) error {
	return fmt.Errorf("%w: it was %s", model.ErrSettled, state)
}

// acknowledge settles a delivery, unless it was already.
func (s *subscription) acknowledge(d *delivery, at time.Time) {
	if d.owed() {
		d.settle(catalogue.Acknowledged, at)
		s.Activity.Acknowledged = later(s.Activity.Acknowledged, at)
		s.Activity.Acknowledgements++
	}
}

func (c *Catalogue) find(by model.AccountRef, ref model.SubscriptionRef) (*subscription, error) {
	return c.findOpen(by, ref, false)
}

// findOpen can also let managers in.
func (c *Catalogue) findOpen(by model.AccountRef, ref model.SubscriptionRef, managers bool) (*subscription, error) {
	s, err := c.findFor(by, ref, managers)
	if err != nil {
		return nil, err
	} else if !s.Ended.IsZero() {
		return nil, fmt.Errorf("%w: subscription %s has ended", model.ErrClosed, ref)
	}
	return s, c.allows(ref.ChannelRef, catalogue.Stage.Collecting)
}

func (c *Catalogue) findFor(by model.AccountRef, ref model.SubscriptionRef, managers bool) (*subscription, error) {
	s := c.subscriptions[ref]
	if err := need(c.accounts[by] != nil, "account", by); err != nil {
		return nil, err
	} else if err := need(s != nil, "subscription", ref); err != nil {
		return nil, err
	} else if !slices.Contains(s.Accounts, by) && !(managers && c.manages(by, ref.Group)) {
		return nil, fmt.Errorf("%w: %s", model.ErrNotSubscriber, ref)
	}
	return s, nil
}

func (c *Catalogue) Pending(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, after string, limit int) ([]catalogue.Pending, error) {
	defer c.lock()()
	s, err := c.find(by, ref)
	if err != nil {
		return nil, err
	}
	start := -1
	if after != "" {
		if start, err = c.findMessage(ref.ChannelRef, after); err != nil {
			return nil, err
		}
	}
	rest := map[*message]bool{}
	for _, m := range c.messages[start+1:] {
		rest[m] = true
	}
	var out []catalogue.Pending
	if s.Courtesy {
		for _, m := range c.messages[start+1:] {
			if s.sees(m) && !m.done && len(out) < limit {
				out = append(out, c.pending(&delivery{m: m}))
			}
		}
		return out, nil
	}
	for _, d := range s.deliveries {
		if d.waiting() && rest[d.m] && len(out) < limit {
			out = append(out, c.pending(d))
		}
	}
	return out, nil
}

// sees reports whether a courtesy subscription can see a message, if it still has
// its content.
func (s *subscription) sees(m *message) bool {
	return m.publisher.ChannelRef == s.ChannelRef && (s.Earlier || !m.at.Before(s.Created.At))
}

// look is Fetch for a courtesy subscription.
func (c *Catalogue) look(s *subscription, id string, at time.Time) (catalogue.Pending, error) {
	i := slices.IndexFunc(c.messages, func(m *message) bool { return m.id == id && s.sees(m) })
	if i < 0 {
		return catalogue.Pending{}, need(false, "message", id)
	}
	m := c.messages[i]
	if err := m.kept(); err != nil {
		return catalogue.Pending{}, err
	}
	if c.blobs[m.fp].damaged {
		return catalogue.Pending{}, model.ErrDamaged
	}
	s.Activity.Fetched = later(s.Activity.Fetched, at)
	return c.pending(&delivery{m: m}), nil
}

func (c *Catalogue) pending(d *delivery) catalogue.Pending {
	var key content.Key
	if b := c.blobs[d.m.fp]; b != nil {
		key = b.key
	}
	return catalogue.Pending{Message: d.m.id, Fingerprint: d.m.fp, Name: d.m.name, Description: d.m.description,
		Publisher: d.m.publisher.Publisher, Published: d.m.at, Fetched: d.fetched, Content: key}
}

func (c *Catalogue) Fetch(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, id string, at time.Time) (catalogue.Pending, error) {
	defer c.lock()()
	s, err := c.find(by, ref)
	if err != nil {
		return catalogue.Pending{}, err
	}
	if s.Courtesy {
		return c.look(s, id, at)
	}
	i := slices.IndexFunc(s.deliveries, func(d *delivery) bool { return d.m.id == id })
	if i < 0 {
		return catalogue.Pending{}, need(false, "message", id)
	}
	if s.Queue || s.deliveries[i].current() != nil {
		return catalogue.Pending{}, model.ErrClaimFirst
	}
	d := s.deliveries[i]
	if d.state != catalogue.Waiting && d.state != catalogue.Acknowledged {
		return catalogue.Pending{}, settled(d.state)
	}
	if err := d.m.kept(); err != nil {
		return catalogue.Pending{}, err
	}
	if c.blobs[d.m.fp].damaged {
		return catalogue.Pending{}, model.ErrDamaged
	}
	d.fetch(at)
	s.Activity.Fetched = later(s.Activity.Fetched, d.fetched)
	return c.pending(d), nil
}

func (c *Catalogue) Acknowledge(_ context.Context, by model.AccountRef, ref model.SubscriptionRef, id string, fp model.Fingerprint, at time.Time) error {
	defer c.lock()()
	s, err := c.find(by, ref)
	if err != nil {
		return err
	}
	if s.Courtesy {
		return model.ErrCourtesy
	}
	i := slices.IndexFunc(s.deliveries, func(d *delivery) bool { return d.m.id == id })
	if i < 0 {
		return need(false, "message", id)
	}
	if s.Queue || s.deliveries[i].current() != nil {
		return model.ErrClaimFirst
	}
	if s.deliveries[i].m.fp != fp {
		return model.ErrMismatch
	}
	if d := s.deliveries[i]; d.state != catalogue.Waiting && d.state != catalogue.Acknowledged {
		return settled(d.state)
	}
	s.acknowledge(s.deliveries[i], at)
	return nil
}

func (c *Catalogue) Forgotten(_ context.Context, keys []content.Key) ([]content.Key, error) {
	defer c.lock()()
	known := map[content.Key]bool{}
	for _, b := range c.blobs {
		known[b.key] = true
	}
	return slices.DeleteFunc(slices.Clone(keys), func(k content.Key) bool { return known[k] }), nil
}
