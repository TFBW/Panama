package cataloguetest

import (
	"fmt"
	"slices"
	"testing"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// A subscription can begin with whatever the channel still has.
func withBacklog(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10}) // and so there is an alert after 5
	_, gone, _ := publishAt(t, c, logs, now.Add(-30*day))
	reclaim(t, c, now, 1, missed{logsArchive: 1, logsBilling: 1}, gone)
	fp1, k1, m1 := publishAt(t, c, logs, now.Add(-20*day))
	_, _, withdrawn := publishAt(t, c, logs, now.Add(-3*day))
	want(t, "withdraw", c.Withdraw(ctx, site1, logs, withdrawn, because("wrong")), nil)
	_, _, m2 := publishAt(t, c, logs, now.Add(-2*day))
	publishAt(t, c, usage, now.Add(-day)) // which is another channel
	for s, a := range map[model.SubscriptionRef]model.AccountRef{logsArchive: site2, logsBilling: loader} {
		want(t, "collected by all", c.Acknowledge(ctx, a, s, m1, fp1, now), nil)
	}

	s := subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "all"}, site1)
	s.Earlier = true
	owes := func(want ...string) {
		t.Helper()
		ps, err := c.Pending(ctx, site1, s.SubscriptionRef, "", 10)
		var got []string
		for _, p := range ps {
			got = append(got, p.Message)
		}
		if err != nil || !slices.Equal(got, want) {
			t.Errorf("it is owed %v, %v; want %v", got, err, want)
		}
	}
	want(t, "subscribe", c.CreateSubscription(ctx, s), nil)
	owes(m1, m2)
	es, err := c.Events(ctx, catalogue.EventQuery{Newest: true, Limit: 1})
	if err != nil || len(es) != 1 || es[0].Type != "subscription.created" || fmt.Sprint(es[0].Data["backlog"]) != "2" {
		t.Errorf("the event is %+v, %v", es, err)
	}
	_, _, m3 := publishAt(t, c, logs, now)
	owes(m1, m2, m3)
	wantPending(t, c, logsArchive, m2, m3)

	// Nobody is late with files that are older than their subscription until they
	// have had as long as anybody else.
	got := get(t, c, s.SubscriptionRef)
	if !got.Earlier || got.Backlog.Messages != 3 || !got.Backlog.Oldest.Equal(now.Add(-20*day)) || !got.WaitingSince().Equal(now) {
		t.Errorf("it is %+v", got)
	}
	if a, b := got.Health(now.Add(5*day)), got.Health(now.Add(5*day+1)); a != catalogue.Current || b != catalogue.Late {
		t.Errorf("health is %s and then %s", a, b)
	}
	if other := get(t, c, logsArchive); other.Earlier || other.Backlog.Messages != 2 {
		t.Errorf("another is %+v", other)
	}

	// It cannot be changed, but the rest can.
	got.Earlier, got.Title = false, "New"
	want(t, "take the backlog away", c.UpdateSubscription(ctx, got, by), model.ErrInvalid)
	got.Earlier = true
	want(t, "change the title", c.UpdateSubscription(ctx, got, by), nil)
	plain := get(t, c, logsArchive)
	plain.Earlier = true
	want(t, "add a backlog", c.UpdateSubscription(ctx, plain, by), model.ErrInvalid)
	owes(m1, m2, m3)

	// A file does not get more time because somebody else would like to have it.
	if !got.FirstLoss().Equal(now.Add(-10 * day)) {
		t.Errorf("the first loss is at %s", got.FirstLoss())
	}
	reclaim(t, c, now, 1, missed{s.SubscriptionRef: 1}, k1)
	owes(m2, m3)

	// It works for a queue too, the oldest first.
	q := subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "queue"}, site1)
	q.Earlier, q.Queue = true, true
	want(t, "queue", c.CreateSubscription(ctx, q), nil)
	var claimed []string
	for range 3 {
		if w, ok, err := c.Claim(ctx, catalogue.Claim{Account: site1, Subscription: q.SubscriptionRef, At: now}); err != nil {
			t.Error(err)
		} else if ok {
			claimed = append(claimed, w.Message)
		}
	}
	if !slices.Equal(claimed, []string{m2, m3}) {
		t.Errorf("the queue gave %v, want %v", claimed, []string{m2, m3})
	}

	// If there is nothing, that is no trouble.
	none := subscribe(model.SubscriptionRef{ChannelRef: quiet, Subscription: "all"}, site1)
	none.Earlier = true
	want(t, "nothing there", c.CreateSubscription(ctx, none), nil)
	if x := get(t, c, none.SubscriptionRef); !x.Earlier || x.Late(now.Add(1000*day)) || !x.WaitingSince().IsZero() {
		t.Errorf("with nothing, it is %+v", x)
	}
}
