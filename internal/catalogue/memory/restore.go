package memory

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) RestoreChannel(_ context.Context, d catalogue.ChannelDump, as model.ChannelRef, by catalogue.Created, dry bool) (out catalogue.Restored, err error) {
	r, err := d.Records(as)
	if err != nil {
		return out, err
	}
	defer c.lock()()
	// Work everything out before changing anything.
	if c.channels[as] != nil {
		return out, fmt.Errorf("%w: channel %s", model.ErrExists, as)
	}
	out = catalogue.Restored{Channel: as, Messages: len(r.Messages)}
	for _, g := range r.Groups {
		if c.groups[g.Name] == nil {
			out.Groups = append(out.Groups, g.Name)
		}
	}
	if c.groups[as.Group] == nil && !slices.Contains(out.Groups, as.Group) {
		return catalogue.Restored{}, need(false, "group", as.Group)
	}
	for _, a := range r.Accounts {
		if c.accounts[a.AccountRef] == nil {
			out.Accounts = append(out.Accounts, a.AccountRef)
		} else {
			out.Existing = append(out.Existing, a.AccountRef)
		}
	}
	credentials := slices.DeleteFunc(slices.Clone(r.Credentials), func(k catalogue.Credential) bool { return !slices.Contains(out.Accounts, k.Account) })
	for i, k := range credentials {
		for _, other := range append(slices.Clone(c.credentials), credentials[:i]...) {
			if k.ID == other.ID || k.Certificate != nil && other.Certificate != nil && sameCertificate(k.Certificate, other.Certificate) {
				return catalogue.Restored{}, fmt.Errorf("%w: the certificate is registered already", model.ErrExists)
			}
		}
	}
	missing := map[model.Fingerprint]content.Key{}
	for _, m := range r.Messages {
		if slices.ContainsFunc(c.messages, func(x *message) bool { return x.id == m.ID }) {
			return catalogue.Restored{}, fmt.Errorf("%w: message %s", model.ErrExists, m.ID)
		}
		if !m.Owed {
			continue
		}
		out.Owed++
		if b := c.blobs[m.Fingerprint]; (b == nil || b.damaged) && missing[m.Fingerprint] == "" {
			missing[m.Fingerprint] = content.NewKey(m.Fingerprint)
			out.Missing = append(out.Missing, missing[m.Fingerprint])
		}
	}
	if dry {
		return out, nil
	}

	for _, g := range r.Groups {
		if slices.Contains(out.Groups, g.Name) {
			g.Created, g.Version = clip(g.Created), 1
			c.groups[g.Name] = &g
			g2 := g
			g2.Created = by
			c.record(g2.Creation())
		}
	}
	for _, a := range r.Accounts {
		if slices.Contains(out.Accounts, a.AccountRef) {
			a.Created, a.Version = clip(a.Created), 1
			c.accounts[a.AccountRef] = &a
			a2 := a
			a2.Created = by
			c.record(a2.Creation())
		}
	}
	for _, k := range credentials {
		k.Created = clip(k.Created)
		c.credentials = append(c.credentials, k)
		k.Created = by
		c.record(k.Creation())
	}
	ch := r.Channel
	ch.Created, ch.Version = clip(ch.Created), 1
	c.channels[as] = &ch
	for _, p := range r.Publishers {
		p.Created, p.Version, p.Accounts = clip(p.Created), 1, sorted(p.Accounts)
		c.publishers[p.PublisherRef] = &p
	}
	for _, s := range r.Subscriptions {
		s.Created, s.Version, s.Accounts = clip(s.Created), 1, sorted(s.Accounts)
		c.subscriptions[s.SubscriptionRef] = &subscription{Subscription: s}
	}
	for _, n := range r.Notes {
		c.addNote(n.About, n.Note)
	}
	for _, m := range r.Messages {
		x := &message{id: m.ID, name: m.Name, description: m.Description, publisher: model.PublisherRef{ChannelRef: as, Publisher: m.Publisher},
			account: m.Account, uploaded: m.Uploaded, fp: m.Fingerprint, at: m.Published.Truncate(time.Millisecond), done: !m.Owed, withdrawal: m.Withdrawal}
		c.messages = append(c.messages, x)
		for _, d := range m.Deliveries {
			s := c.subscriptions[model.SubscriptionRef{ChannelRef: as, Subscription: d.Subscription}]
			s.deliveries = append(s.deliveries, &delivery{m: x, state: d.State, settled: d.Settled, first: d.First, fetched: d.Last})
		}
	}
	for fp, k := range missing {
		if c.blobs[fp] != nil {
			continue // but damaged
		}
		c.blobs[fp] = &blob{key: k, checked: by.At.Truncate(time.Millisecond), damaged: true}
	}
	c.addNote(catalogue.Subject{Channel: as}, catalogue.RestorationNote(d, by))
	c.record(catalogue.RestorationEvent(out, d, by))
	return out, nil
}

func (c *Catalogue) Supply(_ context.Context, key content.Key, at time.Time) (content.Key, error) {
	fp, err := key.Fingerprint()
	if err != nil {
		return "", err
	}
	defer c.lock()()
	b := c.blobs[fp]
	if b == nil {
		return "", fmt.Errorf("%w: nothing needs %s", model.ErrNotFound, fp)
	} else if !b.damaged {
		return "", fmt.Errorf("%w: %s, and there is nothing wrong with it", model.ErrExists, fp)
	}
	old := b.key
	*b = blob{key: key, checked: at.Truncate(time.Millisecond)}
	return old, nil
}

func (c *Catalogue) Reconcile(_ context.Context, present []content.Key, _ time.Time) (sound, damaged int, _ error) {
	defer c.lock()()
	have := map[content.Key]bool{}
	for _, k := range present {
		have[k] = true
	}
	for b := range maps.Values(c.blobs) {
		b.checked, b.damaged = time.UnixMilli(0), !have[b.key]
		if b.damaged {
			damaged++
		} else {
			sound++
		}
	}
	return sound, damaged, nil
}

func (c *Catalogue) RecheckDamaged(context.Context) error {
	defer c.lock()()
	for b := range maps.Values(c.blobs) {
		if b.damaged {
			b.checked = time.UnixMilli(0)
		}
	}
	return nil
}
