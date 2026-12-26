package cataloguetest

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func authenticate(c catalogue.Catalogue, a model.AccountRef, hash [32]byte) error {
	got, _, err := c.Authenticate(ctx, a, hash)
	if err == nil && got.AccountRef != a {
		return fmt.Errorf("authenticated %s as %s", a, got.AccountRef)
	}
	return err
}

// same compares a record with what was expected. Times are compared by instant.
func same[T any](t *testing.T, what string, got T, err error, want T, at func(*T) *time.Time) {
	t.Helper()
	if err != nil {
		t.Errorf("%s: %v", what, err)
		return
	}
	if !at(&got).Equal(*at(&want)) {
		t.Errorf("%s: time is %v, want %v", what, *at(&got), *at(&want))
	}
	*at(&got), *at(&want) = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%s is\n%+v, want\n%+v", what, got, want)
	}
}

var (
	ninety       = 90
	about        = catalogue.About{Title: "T", Purpose: "Pürpose\nin two lines", Team: "Tm", Contact: "C"}
	quota        = int64(5)
	quarter, gap = 0.25, 25.5
	review       = time.Date(2027, 3, 4, 0, 0, 0, 0, time.UTC)
	inG          = model.ChannelRef{Group: "g", Channel: "c"}

	fullGroup   = catalogue.Group{Name: "g", Title: "T", Team: "Tm", Contact: "C", Created: by, Version: 1}
	fullAccount = catalogue.Account{AccountRef: model.AccountRef{Group: "g", Account: "a"}, Title: "T", Kind: catalogue.Person, Team: "Tm", Contact: "C",
		StagingQuota: &quota, Created: by, Version: 1}
	fullChannel      = catalogue.Channel{Retention: catalogue.Retention{MinDays: 30, MaxDays: &ninety, AlertAfterDays: &quarter}, ChannelRef: inG, About: about, Content: "CSV", Naming: catalogue.Naming{Pattern: "a+", Template: "{name}", Unique: true, TimeZone: "Asia/Tokyo"}, Open: true, MaxFile: &quota, Stage: catalogue.Deprecated, Notice: "Use g/d", Created: by, Version: 1}
	fullPublisher    = catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: inG, Publisher: "p"}, About: about, ExpectedGapHours: &gap, Accounts: []model.AccountRef{loader, site1}, ChannelStage: catalogue.Deprecated, Created: by, Version: 1}
	fullSubscription = catalogue.Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: inG, Subscription: "s"}, About: about, Depends: "invoices", ReviewBy: review, Retention: catalogue.Retention{MinDays: 30, MaxDays: &ninety, AlertAfterDays: &quarter},
		Accounts: []model.AccountRef{loader, site1}, Created: by, Version: 1}
)

func createFull(t *testing.T, c catalogue.Catalogue) {
	t.Helper()
	want(t, "group", c.CreateGroup(ctx, fullGroup), nil)
	want(t, "account", c.CreateAccount(ctx, fullAccount), nil)
	want(t, "channel", c.CreateChannel(ctx, fullChannel), nil)
	p, s := fullPublisher, fullSubscription
	p.Accounts, s.Accounts = []model.AccountRef{site1, loader}, []model.AccountRef{site1, loader} // the order must not matter
	want(t, "publisher", c.CreatePublisher(ctx, p), nil)
	want(t, "subscription", c.CreateSubscription(ctx, s), nil)
}

func groupAt(g *catalogue.Group) *time.Time               { return &g.Created.At }
func accountAt(a *catalogue.Account) *time.Time           { return &a.Created.At }
func channelAt(c *catalogue.Channel) *time.Time           { return &c.Created.At }
func publisherAt(p *catalogue.Publisher) *time.Time       { return &p.Created.At }
func subscriptionAt(s *catalogue.Subscription) *time.Time { return &s.Created.At }

func records(t *testing.T, c catalogue.Catalogue) {
	createFull(t, c)
	g, err := c.GetGroup(ctx, "g")
	same(t, "group", g, err, fullGroup, groupAt)
	a, err := c.GetAccount(ctx, fullAccount.AccountRef)
	same(t, "account", a, err, fullAccount, accountAt)
	ch, err := c.GetChannel(ctx, inG)
	w := fullChannel
	w.Readers = 1
	same(t, "channel", ch, err, w, channelAt)
	p, err := c.GetPublisher(ctx, fullPublisher.PublisherRef)
	same(t, "publisher", p, err, fullPublisher, publisherAt)
	s, err := c.GetSubscription(ctx, fullSubscription.SubscriptionRef)
	same(t, "subscription", s, err, fullSubscription, subscriptionAt)

	_, err = c.GetGroup(ctx, "x")
	want(t, "no such group", err, model.ErrNotFound)
	_, err = c.GetAccount(ctx, account("g/x"))
	want(t, "no such account", err, model.ErrNotFound)
	_, err = c.GetChannel(ctx, channel("g/x"))
	want(t, "no such channel", err, model.ErrNotFound)
	_, err = c.GetPublisher(ctx, model.PublisherRef{ChannelRef: logs, Publisher: "p"})
	want(t, "publisher on another channel", err, model.ErrNotFound)
	_, err = c.GetSubscription(ctx, model.SubscriptionRef{ChannelRef: logs, Subscription: "s"})
	want(t, "subscription to another channel", err, model.ErrNotFound)

	// Nobody becomes an administrator just by being created as one.
	boss := catalogue.Account{AccountRef: account("g/boss"), Kind: catalogue.Person, Administrator: true}
	want(t, "create", c.CreateAccount(ctx, boss), nil)
	if a, _ := c.GetAccount(ctx, boss.AccountRef); a.Administrator {
		t.Error("an account was created as an administrator")
	}
	for range 2 {
		want(t, "make administrator", c.MakeAdministrator(ctx, boss.AccountRef, by), nil)
	}
	if a, _ := c.GetAccount(ctx, boss.AccountRef); !a.Administrator || a.Version != 2 {
		t.Errorf("after MakeAdministrator: %+v", a)
	}
	// Somebody must remain in charge.
	disable := func(name string, d bool) error {
		a, err := c.GetAccount(ctx, account(name))
		want(t, "get "+name, err, nil)
		a.Disabled = d
		return c.UpdateAccount(ctx, a, by)
	}
	want(t, "disable the only administrator", disable("g/boss", true), model.ErrLastAdministrator)
	want(t, "second administrator", c.MakeAdministrator(ctx, fullAccount.AccountRef, by), nil)
	want(t, "disable one of two", disable("g/boss", true), nil)
	want(t, "disable the other", disable("g/a", true), model.ErrLastAdministrator)
	want(t, "enable the first", disable("g/boss", false), nil)
	want(t, "disable the other now", disable("g/a", true), nil)
	want(t, "make nobody administrator", c.MakeAdministrator(ctx, account("g/x"), by), model.ErrNotFound)
}

func lists(t *testing.T, c catalogue.Catalogue) {
	// Everything in order of name, a page at a time.
	walk := func(what string, want []string, page func(catalogue.Page) ([]string, error)) {
		t.Helper()
		var got []string
		p := catalogue.Page{Limit: 2}
		for {
			names, err := page(p)
			if err != nil {
				t.Errorf("%s: %v", what, err)
				return
			}
			if len(names) == 0 {
				break
			}
			got = append(got, names...)
			p.After = names[len(names)-1]
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	want(t, "group", c.CreateGroup(ctx, catalogue.Group{Name: "Z"}), nil) // capitals first
	walk("groups", []string{"Z", "billing", "isp"}, func(p catalogue.Page) (out []string, err error) {
		gs, err := c.ListGroups(ctx, p)
		for _, g := range gs {
			out = append(out, g.Name)
		}
		return out, err
	})
	want(t, "account", c.CreateAccount(ctx, catalogue.Account{AccountRef: account("isp/zoe"), Kind: catalogue.Person}), nil)
	walk("accounts", []string{"site1", "site2", "zoe"}, func(p catalogue.Page) (out []string, err error) {
		as, err := c.ListAccounts(ctx, "isp", p)
		for _, a := range as {
			out = append(out, a.Account)
		}
		return out, err
	})
	walk("channels", []string{"audit", "logs", "quiet"}, func(p catalogue.Page) (out []string, err error) {
		cs, err := c.ListChannels(ctx, "isp", p)
		for _, ch := range cs {
			if ch.Channel == "logs" && ch.Readers != 2 {
				t.Errorf("logs has %d readers, want 2", ch.Readers)
			}
			out = append(out, ch.Channel)
		}
		return out, err
	})
	walk("publishers", []string{"routine", "urgent"}, func(p catalogue.Page) (out []string, err error) {
		ps, err := c.ListPublishers(ctx, audit, p)
		for _, x := range ps {
			if !slices.Equal(x.Accounts, []model.AccountRef{site1}) {
				t.Errorf("%s has accounts %v", x, x.Accounts)
			}
			out = append(out, x.Publisher)
		}
		return out, err
	})
	walk("subscriptions", []string{"archive", "billing"}, func(p catalogue.Page) (out []string, err error) {
		ss, err := c.ListSubscriptions(ctx, logs, p)
		for _, s := range ss {
			out = append(out, s.Subscription)
		}
		return out, err
	})
	p := catalogue.Page{Limit: 1}
	_, err := c.ListAccounts(ctx, "x", p)
	want(t, "accounts of no group", err, model.ErrNotFound)
	_, err = c.ListChannels(ctx, "x", p)
	want(t, "channels of no group", err, model.ErrNotFound)
	_, err = c.ListPublishers(ctx, channel("isp/x"), p)
	want(t, "publishers of no channel", err, model.ErrNotFound)
	_, err = c.ListSubscriptions(ctx, channel("isp/x"), p)
	want(t, "subscriptions of no channel", err, model.ErrNotFound)
}

func updates(t *testing.T, c catalogue.Catalogue) {
	createFull(t, c)
	new := catalogue.About{Title: "T2", Purpose: "P2", Team: "Tm2", Contact: "C2"}
	later := catalogue.Created{At: now.Add(time.Hour), By: "someone/else"} // must be ignored

	g := fullGroup
	g.Title, g.Team, g.Contact, g.Created = "T2", "Tm2", "C2", later
	want(t, "update group", c.UpdateGroup(ctx, g, by), nil)
	want(t, "update group again", c.UpdateGroup(ctx, g, by), model.ErrStale)
	g.Created, g.Version = by, 2
	got, err := c.GetGroup(ctx, "g")
	same(t, "group", got, err, g, groupAt)

	a := fullAccount
	a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, a.Disabled, a.BelievedFrom, a.Administrator, a.Created = "T2", catalogue.System, "Tm2", "C2", nil, true, []string{"10.1.0.0/16", "2001:db8::/64 via 10.0.0.1"}, true, later
	want(t, "update account", c.UpdateAccount(ctx, a, by), nil)
	want(t, "update account again", c.UpdateAccount(ctx, a, by), model.ErrStale)
	a.Version, a.Kind = 2, catalogue.Person
	want(t, "a person who need not sign in", c.UpdateAccount(ctx, a, by), model.ErrInvalid)
	a.Kind = catalogue.System
	for _, wrong := range [][]string{{"10.1.0.0/16", "10.1.2.3/8"}, {""}, make([]string, 1001)} {
		b := a
		b.BelievedFrom = wrong
		want(t, "places that make no sense", c.UpdateAccount(ctx, b, by), model.ErrInvalid)
	}
	a.Created, a.Administrator = by, false
	gotA, err := c.GetAccount(ctx, a.AccountRef)
	same(t, "account", gotA, err, a, accountAt)

	ch := fullChannel
	ch.About, ch.Content, ch.Created, ch.Readers = new, "XML", later, 99
	ch.Retention, ch.Stage, ch.Notice, ch.Withdrawals = catalogue.Retention{MinDays: 3}, catalogue.Active, "", 99
	ch.Naming, ch.Open, ch.MaxFile, ch.Published = catalogue.Naming{}, false, nil, 99
	want(t, "update channel", c.UpdateChannel(ctx, ch, by), nil)
	want(t, "update channel again", c.UpdateChannel(ctx, ch, by), model.ErrStale)
	ch.Created, ch.Version, ch.Readers, ch.Withdrawals, ch.Published = by, 2, 1, 0, 0
	gotC, err := c.GetChannel(ctx, inG)
	same(t, "channel", gotC, err, ch, channelAt)

	p := fullPublisher
	p.About, p.Accounts, p.Created = new, []model.AccountRef{site2, site1}, later
	p.ExpectedGapHours, p.Messages, p.Bytes, p.LastPublished = nil, 99, 99, now
	p.Ended = now
	want(t, "update publisher", c.UpdatePublisher(ctx, p, by), nil)
	want(t, "update publisher again", c.UpdatePublisher(ctx, p, by), model.ErrStale)
	p.Accounts, p.Created, p.Version = []model.AccountRef{site1, site2}, by, 2
	p.Messages, p.Bytes, p.LastPublished, p.Ended, p.ChannelStage = 0, 0, time.Time{}, time.Time{}, catalogue.Active
	gotP, err := c.GetPublisher(ctx, p.PublisherRef)
	same(t, "publisher", gotP, err, p, publisherAt)

	s := fullSubscription
	s.Queue, s.ReviewBy, s.SilencedUntil, s.Activity.Misses = true, time.Time{}, now, 99
	s.Ended = now
	s.Retention = catalogue.Retention{MinDays: 99}
	s.About, s.Depends, s.Accounts, s.Created, s.Backlog.Messages = new, "", []model.AccountRef{site2}, later, 99
	want(t, "update subscription", c.UpdateSubscription(ctx, s, by), nil)
	want(t, "update subscription again", c.UpdateSubscription(ctx, s, by), model.ErrStale)
	s.Created, s.Version, s.Backlog.Messages, s.Ended = by, 2, 0, time.Time{}
	s.Retention, s.SilencedUntil, s.Activity.Misses = catalogue.Retention{MinDays: 3}, time.Time{}, 0
	gotS, err := c.GetSubscription(ctx, s.SubscriptionRef)
	same(t, "subscription", gotS, err, s, subscriptionAt)

	// Taking an account off a record takes the role away.
	_, err = c.Pending(ctx, loader, s.SubscriptionRef, "", 1)
	want(t, "former subscriber", err, model.ErrNotSubscriber)
	_, err = c.Pending(ctx, site2, s.SubscriptionRef, "", 1)
	want(t, "new subscriber", err, nil)

	// A refused update changes nothing.
	p.Accounts, p.Title = []model.AccountRef{account("isp/nobody")}, "T3"
	want(t, "unknown account", c.UpdatePublisher(ctx, p, by), model.ErrNotFound)
	p.Accounts = nil
	want(t, "no accounts", c.UpdatePublisher(ctx, p, by), model.ErrInvalid)
	if gotP, _ = c.GetPublisher(ctx, p.PublisherRef); gotP.Title != "T2" || len(gotP.Accounts) != 2 {
		t.Errorf("after refused updates: %+v", gotP)
	}
	ch.Purpose = ""
	want(t, "no purpose", c.UpdateChannel(ctx, ch, by), model.ErrInvalid)
	want(t, "no such group", c.UpdateGroup(ctx, catalogue.Group{Name: "x", Version: 1}, by), model.ErrNotFound)
}

func roles(t *testing.T, c catalogue.Catalogue) {
	for a, w := range map[model.AccountRef][]catalogue.Role{
		site1:    {{Role: "publisher", On: "billing/usage"}, {Role: "publisher", On: "isp/audit"}, {Role: "publisher", On: "isp/logs"}},
		loader:   {{Role: "subscriber", On: "billing/usage/load"}, {Role: "subscriber", On: "isp/logs/billing"}},
		stranger: nil,
	} {
		if got, err := c.Roles(ctx, a); err != nil || !slices.Equal(got, w) {
			t.Errorf("%s: %v, %v; want %v", a, got, err, w)
		}
	}
}

func secretList(t *testing.T, c catalogue.Catalogue) {
	for i, id := range []string{"b", "a"} {
		want(t, "create", c.CreateCredential(ctx, catalogue.Credential{Account: site1, ID: id, Title: "for " + id, Hash: [32]byte{byte(i)},
			Created: catalogue.Created{At: now.Add(time.Duration(i) * time.Minute), By: "x"}}), nil)
	}
	list := func(n int) []catalogue.Credential {
		t.Helper()
		got, err := c.ListCredentials(ctx, site1)
		if err != nil || len(got) != n {
			t.Fatalf("ListCredentials = %v, %v; want %d", got, err, n)
		}
		return got
	}
	if s := list(2)[0]; s.ID != "b" || s.Title != "for b" || s.Account != site1 || !s.Created.At.Equal(now) || s.Created.By != "x" {
		t.Errorf("the oldest is %+v", s)
	}
	if got, err := c.ListCredentials(ctx, site2); err != nil || len(got) != 0 {
		t.Errorf("another account's secrets: %v, %v", got, err)
	}
	want(t, "revoke someone else's", c.RevokeCredential(ctx, site2, "b", by), model.ErrNotFound)
	want(t, "revoke", c.RevokeCredential(ctx, site1, "b", by), nil)
	want(t, "revoke again", c.RevokeCredential(ctx, site1, "b", by), model.ErrNotFound)
	want(t, "use the one revoked", authenticate(c, site1, [32]byte{0}), model.ErrBadSecret)
	want(t, "use the other", authenticate(c, site1, [32]byte{1}), nil)
	list(1)
}

func disabled(t *testing.T, c catalogue.Catalogue) {
	want(t, "create", c.CreateCredential(ctx, catalogue.Credential{Account: site1, ID: "x", Created: by}), nil)
	set := func(d bool) {
		a, err := c.GetAccount(ctx, site1)
		a.Disabled = d
		want(t, "get", err, nil)
		want(t, "update", c.UpdateAccount(ctx, a, by), nil)
	}
	set(true)
	want(t, "while disabled", authenticate(c, site1, [32]byte{}), model.ErrBadSecret)
	set(false)
	want(t, "enabled again", authenticate(c, site1, [32]byte{}), nil)
}

func backlog(t *testing.T, c catalogue.Catalogue) {
	f, g := file(), file()
	stage(t, c, site1, f, "")
	stage(t, c, site1, g, "")
	m := publish(t, c, request(site1, f, logs))[0]
	r := request(site1, g, logs)
	r.At = now.Add(time.Hour)
	publish(t, c, r)
	check := func(ref model.SubscriptionRef, n int64, oldest time.Time) {
		t.Helper()
		s, err := c.GetSubscription(ctx, ref)
		if err != nil || s.Backlog.Messages != n || s.Backlog.Bytes != 100*n || !s.Backlog.Oldest.Equal(oldest) {
			t.Errorf("%s: %+v, %v; want %d messages since %v", ref, s.Backlog, err, n, oldest)
		}
	}
	check(logsArchive, 2, now)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m.Message, f, now), nil)
	check(logsArchive, 1, now.Add(time.Hour))
	check(logsBilling, 2, now)
	check(usageLoad, 0, time.Time{})
	if ss, err := c.ListSubscriptions(ctx, logs, catalogue.Page{Limit: 9}); err != nil || ss[0].Backlog.Messages != 1 || ss[1].Backlog.Messages != 2 {
		t.Errorf("in a list: %+v, %v", ss, err)
	}
}
