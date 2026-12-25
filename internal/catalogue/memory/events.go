package memory

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) record(e catalogue.Event) {
	c.lastEvent++
	e.ID, e.At = strconv.Itoa(c.lastEvent), e.At.Truncate(time.Millisecond)
	text := e.Data.Text()
	e.Data = nil
	if err := json.Unmarshal([]byte(text), &e.Data); err != nil { // so that it looks as if it had been stored
		panic(err)
	}
	c.events = append(c.events, e)
}

// added records that something was created, unless it failed.
func (c *Catalogue) added(err error, e catalogue.Event) error {
	if err == nil {
		c.record(e)
	}
	return err
}

func (c *Catalogue) changed(about *catalogue.Subject, x *catalogue.Change) {
	if x == nil {
		return
	}
	if about != nil {
		c.addNote(*about, x.Note)
	}
	c.record(x.Event)
}

func (c *Catalogue) recordMissed(r catalogue.Removed, now time.Time) {
	byName := func(a, b model.SubscriptionRef) int { return cmp.Compare(a.String(), b.String()) }
	for _, ref := range slices.SortedFunc(maps.Keys(r.Missed), byName) {
		c.record(catalogue.MissedEvent(ref, r.Missed[ref], now))
	}
}

func (c *Catalogue) Clock(context.Context) (catalogue.Clock, error) {
	defer c.lock()()
	return c.clock, nil
}

func (c *Catalogue) SetClock(_ context.Context, k catalogue.Clock) error {
	defer c.lock()()
	c.clock = catalogue.Clock{Trusted: k.Trusted.Truncate(time.Millisecond), Detected: k.Detected.Truncate(time.Millisecond), Waited: k.Waited.Truncate(time.Millisecond)}
	return nil
}

func (c *Catalogue) Record(_ context.Context, e catalogue.Event) error {
	defer c.lock()()
	c.record(e)
	return nil
}

func (c *Catalogue) Events(_ context.Context, q catalogue.EventQuery) (out []catalogue.Event, _ error) {
	defer c.lock()()
	if q.Group != "" && c.groups[q.Group] == nil {
		return nil, need(false, "group", q.Group)
	}
	if q.After == catalogue.Latest {
		q.Newest, q.After, q.Limit = true, "", 1
	}
	after := 0
	if q.After != "" {
		var err error
		if after, err = strconv.Atoi(q.After); err != nil {
			return nil, fmt.Errorf("%w: there is no event %q", model.ErrInvalid, q.After)
		}
	} else if q.Newest {
		after = c.lastEvent + 1
	}
	es := slices.Clone(c.events)
	if q.Newest {
		slices.Reverse(es)
	}
	for _, e := range es {
		id, _ := strconv.Atoi(e.ID)
		if (id > after) == q.Newest || id == after || len(out) == q.Limit || q.Group != "" && e.Group != q.Group || q.Audited && !e.Audited {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

func (c *Catalogue) PruneEvents(_ context.Context, before time.Time, limit int) (n int, _ error) {
	defer c.lock()()
	before = before.Truncate(time.Millisecond)
	c.events = slices.DeleteFunc(c.events, func(e catalogue.Event) bool {
		if n == limit || !e.At.Before(before) {
			return false
		}
		n++
		return true
	})
	return n, nil
}

func (c *Catalogue) Announce(_ context.Context, now time.Time) (n int, _ error) {
	defer c.lock()()
	say := func(name string, is catalogue.Announced, es []catalogue.Event) {
		if len(es) > 0 {
			c.announced[name] = is
		}
		for _, e := range es {
			c.record(e)
			n++
		}
	}
	for _, k := range inOrder(c.publishers, "", func(k model.PublisherRef) []string { return []string{k.Group, k.Channel, k.Publisher} }) {
		if p := c.withStage(*c.publishers[k]); p.Ended.IsZero() {
			name := "publisher " + k.String()
			is, es := p.Announce(c.announced[name], now)
			say(name, is, es)
		}
	}
	for _, k := range inOrder(c.subscriptions, "", func(k model.SubscriptionRef) []string { return []string{k.Group, k.Channel, k.Subscription} }) {
		if s := c.complete(c.subscriptions[k]); s.Ended.IsZero() {
			name := "subscription " + k.String()
			is, es := s.Announce(c.announced[name], now)
			say(name, is, es)
		}
	}
	return n, nil
}

func (c *Catalogue) MakeAdministrator(_ context.Context, r model.AccountRef, by catalogue.Created) error {
	defer c.lock()()
	a, err := get(c.accounts, r, "account")
	if err == nil && !a.Administrator {
		a.Administrator = true
		a.Version++
		c.record(catalogue.AdministratorEvent(r, true, by))
	}
	return err
}

func (c *Catalogue) RemoveAdministrator(_ context.Context, r model.AccountRef, by catalogue.Created) error {
	defer c.lock()()
	a, err := get(c.accounts, r, "account")
	if err != nil {
		return err
	}
	if !a.Administrator {
		return fmt.Errorf("%w: %s is not an administrator", model.ErrNotFound, r)
	}
	for _, x := range c.accounts {
		if x != a && x.Administrator && !x.Disabled {
			a.Administrator = false
			a.Version++
			c.record(catalogue.AdministratorEvent(r, false, by))
			return nil
		}
	}
	return model.ErrLastAdministrator
}

func (c *Catalogue) Administrators(context.Context) (out []model.AccountRef, _ error) {
	defer c.lock()()
	for _, r := range inOrder(c.accounts, "", func(k model.AccountRef) []string { return []string{k.Group, k.Account} }) {
		if c.accounts[r].Administrator {
			out = append(out, r)
		}
	}
	return out, nil
}

func (c *Catalogue) GrantRole(_ context.Context, g catalogue.Grant) error {
	if err := g.Check(); err != nil {
		return err
	}
	defer c.lock()()
	if err := need(c.groups[g.Group] != nil, "group", g.Group); err != nil {
		return err
	}
	if _, err := get(c.accounts, g.Account, "account"); err != nil {
		return model.AtField("account", err)
	}
	if slices.ContainsFunc(c.grants, func(x catalogue.Grant) bool {
		return x.Account == g.Account && x.Group == g.Group && x.Role == g.Role
	}) {
		return fmt.Errorf("%w: %s has that role", model.ErrExists, g.Account)
	}
	g.Created = clip(g.Created)
	c.grants = append(c.grants, g)
	c.record(g.Creation())
	return nil
}

func (c *Catalogue) RevokeRole(_ context.Context, group, id string, by catalogue.Created) error {
	defer c.lock()()
	if err := need(c.groups[group] != nil, "group", group); err != nil {
		return err
	}
	i := slices.IndexFunc(c.grants, func(g catalogue.Grant) bool { return g.Group == group && g.ID == id })
	if i < 0 {
		return need(false, "role", id)
	}
	c.record(c.grants[i].Revocation(by))
	c.grants = slices.Delete(c.grants, i, i+1)
	return nil
}

func (c *Catalogue) ListGrants(_ context.Context, group string) (out []catalogue.Grant, _ error) {
	defer c.lock()()
	if err := need(c.groups[group] != nil, "group", group); err != nil {
		return nil, err
	}
	for _, g := range c.grants {
		if g.Group == group {
			out = append(out, g)
		}
	}
	return out, nil
}

func (c *Catalogue) Manages(_ context.Context, a model.AccountRef, group string) (bool, error) {
	defer c.lock()()
	if _, err := get(c.accounts, a, "account"); err != nil {
		return false, err
	}
	if err := need(c.groups[group] != nil, "group", group); err != nil {
		return false, err
	}
	return c.manages(a, group), nil
}

func (c *Catalogue) manages(a model.AccountRef, group string) bool {
	return c.accounts[a].Administrator || slices.ContainsFunc(c.grants, func(g catalogue.Grant) bool {
		return g.Account == a && g.Group == group && g.Role == catalogue.ChannelManager
	})
}
