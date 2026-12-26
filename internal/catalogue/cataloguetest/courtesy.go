package cataloguetest

import (
	"slices"
	"testing"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// A courtesy subscription only looks. It must leave no trace on what others get,
// or on how long files stay.
func courtesy(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	fp1, k1, m1 := publishAt(t, c, logs, now.Add(-9*day))
	publishAt(t, c, usage, now.Add(-9*day)) // which is another channel
	_, _, m2 := publishAt(t, c, logs, now.Add(-day))

	all := subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "all"}, site1)
	all.Courtesy, all.Earlier = true, true
	later := subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "later"}, site1)
	later.Courtesy = true

	for field, spoil := range map[string]func(*catalogue.Subscription){
		"queue":   func(s *catalogue.Subscription) { s.Queue = true },
		"depends": func(s *catalogue.Subscription) { s.Depends = "The invoices" },
	} {
		s := all
		spoil(&s)
		want(t, "with "+field, c.CreateSubscription(ctx, s), model.ErrInvalid)
	}
	want(t, "all", c.CreateSubscription(ctx, all), nil)
	es, err := c.Events(ctx, catalogue.EventQuery{Newest: true, Limit: 1})
	if err != nil || len(es) != 1 || es[0].Data["courtesy"] != true || es[0].Data["backlog"] != nil {
		t.Errorf("the event is %+v, %v", es, err)
	}
	want(t, "later", c.CreateSubscription(ctx, later), nil)
	_, _, m3 := publishAt(t, c, logs, now)

	sees := func(s catalogue.Subscription, after string, limit int, want ...string) {
		t.Helper()
		ps, err := c.Pending(ctx, site1, s.SubscriptionRef, after, limit)
		var got []string
		for _, p := range ps {
			got = append(got, p.Message)
			if p.Content == "" || p.Name == "" || p.Publisher == "" || p.Published.IsZero() {
				t.Errorf("a file is only %+v", p)
			}
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("%s sees %v, %v; want %v", s.Subscription, got, err, want)
		}
	}
	sees(all, "", 10, m1, m2, m3)
	sees(later, "", 10, m3)

	// A client can go through the list, and remember where it was.
	sees(all, "", 2, m1, m2)
	sees(all, m2, 2, m3)
	sees(all, m3, 2)
	sees(later, m1, 2, m3)
	_, err = c.Pending(ctx, site1, all.SubscriptionRef, "nothing", 2)
	want(t, "after a message that never was", err, model.ErrNotFound)
	if ps, err := c.Pending(ctx, site2, logsArchive, m1, 10); err != nil || len(ps) != 2 || ps[0].Message != m2 {
		t.Errorf("an ordinary one after the first: %v, %v", ps, err)
	}

	// Fetching changes nothing but when that last happened.
	fetch := func(s catalogue.Subscription, m string) error {
		_, err := c.Fetch(ctx, site1, s.SubscriptionRef, m, now.Add(day))
		return err
	}
	want(t, "fetch", fetch(all, m1), nil)
	sees(all, "", 10, m1, m2, m3)
	want(t, "fetch what was there before", fetch(later, m1), model.ErrNotFound)
	want(t, "fetch nothing", fetch(all, "nothing"), model.ErrNotFound)
	want(t, "acknowledge", c.Acknowledge(ctx, site1, all.SubscriptionRef, m1, fp1, now), model.ErrCourtesy)
	want(t, "acknowledge nothing", c.Acknowledge(ctx, site1, all.SubscriptionRef, "nothing", fp1, now), model.ErrCourtesy)
	_, _, err = c.Claim(ctx, catalogue.Claim{Account: site1, Subscription: all.SubscriptionRef, At: now})
	want(t, "claim", err, model.ErrNotQueue)
	_, err = c.Pending(ctx, loader, all.SubscriptionRef, "", 10)
	want(t, "somebody else", err, model.ErrNotSubscriber)
	got := get(t, c, all.SubscriptionRef)
	if !got.Courtesy || !got.Activity.Fetched.Equal(now.Add(day)) || got.Backlog != (catalogue.Backlog{}) || got.Health(now.Add(1000*day)) != catalogue.Current || !got.FirstLoss().IsZero() {
		t.Errorf("it is %+v", got)
	}

	// It counts for nothing.
	if m, err := c.GetMessage(ctx, logs, m3); err != nil || len(m.Deliveries) != 2 {
		t.Errorf("a file was for %+v, %v; want only the two that are not courtesies", m.Deliveries, err)
	}
	if ch, err := c.GetChannel(ctx, logs); err != nil || ch.Readers != 2 {
		t.Errorf("there are %d readers, %v; want 2", ch.Readers, err)
	}

	// It cannot be made into anything else, but the rest can change.
	for what, change := range map[string]func(*catalogue.Subscription){
		"ordinary": func(s *catalogue.Subscription) { s.Courtesy = false },
		"queue":    func(s *catalogue.Subscription) { s.Queue = true },
		"needed":   func(s *catalogue.Subscription) { s.Depends = "The invoices" },
		"earlier":  func(s *catalogue.Subscription) { s.Earlier = false },
	} {
		s := got
		change(&s)
		want(t, "make it "+what, c.UpdateSubscription(ctx, s, by), model.ErrInvalid)
	}
	got.Title = "New"
	want(t, "change the title", c.UpdateSubscription(ctx, got, by), nil)
	other := get(t, c, logsArchive)
	other.Courtesy = true
	want(t, "make another a courtesy", c.UpdateSubscription(ctx, other, by), model.ErrInvalid)

	// No file stays for it. This one was collected by those who were owed it, so it
	// goes before one that somebody waits for, and nobody has missed anything.
	for s, a := range map[model.SubscriptionRef]model.AccountRef{logsArchive: site2, logsBilling: loader} {
		want(t, "collected by all", c.Acknowledge(ctx, a, s, m1, fp1, now), nil)
	}
	reclaim(t, c, now.Add(2*day), 1, nil, k1)
	sees(all, "", 10, m2, m3)
	sees(all, m1, 10, m2, m3)
	want(t, "fetch what has gone", fetch(all, m1), model.ErrSettled)
	want(t, "withdraw", c.Withdraw(ctx, site1, logs, m2, because("wrong")), nil)
	sees(all, "", 10, m3)
	want(t, "fetch what was withdrawn", fetch(all, m2), model.ErrSettled)
	key := held(t, c, m3)
	if _, err := c.Checked(ctx, key, now, false); err != nil {
		t.Error(err)
	}
	want(t, "fetch what is damaged", fetch(all, m3), model.ErrDamaged)

	want(t, "end", c.EndSubscription(ctx, site1, all.SubscriptionRef, because("done")), nil)
	_, err = c.Pending(ctx, site1, all.SubscriptionRef, "", 10)
	want(t, "after the end", err, model.ErrClosed)
	setStage(t, c, logs, catalogue.Archived)
	_, err = c.Pending(ctx, site1, later.SubscriptionRef, "", 10)
	want(t, "in an archived channel", err, model.ErrClosed)
}
