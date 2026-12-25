package cataloguetest

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

const day = 24 * time.Hour

// setRetention changes how long the logs channel keeps files.
func setRetention(t *testing.T, c catalogue.Catalogue, r catalogue.Retention) {
	t.Helper()
	ch, err := c.GetChannel(ctx, logs)
	want(t, "get channel", err, nil)
	ch.Retention = r
	want(t, "set retention", c.UpdateChannel(ctx, ch, by), nil)
}

type missed = map[model.SubscriptionRef]int

func shred(t *testing.T, c catalogue.Catalogue, at time.Time, lost missed, next time.Time, files ...content.Key) {
	t.Helper()
	got, n, err := c.Shred(ctx, at)
	checkRemoved(t, "Shred at "+at.Sub(now).String(), got, err, lost, files)
	if !n.Equal(next) {
		t.Errorf("after Shred at %s, the next is at %s, want %s", at.Sub(now), n.Sub(now), next.Sub(now))
	}
}

func reclaim(t *testing.T, c catalogue.Catalogue, at time.Time, bytes int64, lost missed, files ...content.Key) {
	t.Helper()
	got, ok, err := c.Reclaim(ctx, at, bytes)
	checkRemoved(t, fmt.Sprintf("Reclaim(%s, %d)", at.Sub(now), bytes), got, err, lost, files)
	if !ok {
		t.Errorf("Reclaim(%s, %d) found too little", at.Sub(now), bytes)
	}
}

func cannotReclaim(t *testing.T, c catalogue.Catalogue, at time.Time, bytes int64) {
	t.Helper()
	got, ok, err := c.Reclaim(ctx, at, bytes)
	checkRemoved(t, fmt.Sprintf("Reclaim(%s, %d)", at.Sub(now), bytes), got, err, nil, nil)
	if ok {
		t.Errorf("Reclaim(%s, %d) says that it found enough", at.Sub(now), bytes)
	}
}

func checkRemoved(t *testing.T, what string, got catalogue.Removed, err error, lost missed, files []content.Key) {
	t.Helper()
	slices.Sort(files)
	slices.Sort(got.Files)
	if err != nil || !maps.Equal(got.Missed, lost) || !slices.Equal(got.Files, files) || got.Bytes != int64(100*len(files)) {
		t.Errorf("%s = %+v, %v; want %v missed and files %v", what, got, err, lost, files)
	}
}

func get(t *testing.T, c catalogue.Catalogue, s model.SubscriptionRef) catalogue.Subscription {
	t.Helper()
	got, err := c.GetSubscription(ctx, s)
	want(t, "get "+s.String(), err, nil)
	return got
}

// publishAt stages and publishes a file at a given time.
func publishAt(t *testing.T, c catalogue.Catalogue, ch model.ChannelRef, at time.Time) (model.Fingerprint, content.Key, string) {
	t.Helper()
	fp := file()
	k := stage(t, c, site1, fp, "")
	r := request(site1, fp, ch)
	r.At = at
	return fp, k, publish(t, c, r)[0].Message
}

// Files that somebody waits for are safe until their minimum retention is over.
// After that they stay until space is needed.
func minimumRetention(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	fp1, k1, m1 := publishAt(t, c, logs, now)
	_, k2, m2 := publishAt(t, c, logs, now.Add(day))
	_, k3, other := publishAt(t, c, usage, now) // which is safe for longer
	want(t, "one is collected", c.Acknowledge(ctx, site2, logsArchive, m1, fp1, now), nil)

	limit := now.Add(10 * day)
	cannotReclaim(t, c, limit.Add(-time.Millisecond), 1)
	shred(t, c, limit.Add(1000*day), nil, time.Time{}) // there is no maximum
	wantPending(t, c, logsBilling, m1, m2)
	cannotReclaim(t, c, limit, 101) // so what there is must not be lost for nothing
	wantPending(t, c, logsBilling, m1, m2)

	reclaim(t, c, limit, 1, missed{logsBilling: 1}, k1)
	cannotReclaim(t, c, limit, 1)
	reclaim(t, c, limit, 0, nil)
	wantPending(t, c, logsBilling, m2)
	wantPending(t, c, logsArchive, m2)
	wantPending(t, c, usageLoad, other)
	if ks := takeGarbage(t, c, 10); len(ks) != 0 {
		t.Errorf("%v was left over", ks)
	}

	s := get(t, c, logsBilling)
	if a := s.Activity; !a.Missed.Equal(limit) || a.Misses != 1 || s.Backlog.Messages != 1 || !s.Backlog.Since.Equal(now.Add(day)) || !s.FirstLoss().Equal(now.Add(11*day)) {
		t.Errorf("after losing a message: %+v", s)
	}
	if h := s.Health(limit); h != catalogue.MissingData {
		t.Errorf("health is %s", h)
	}
	if a := get(t, c, logsArchive).Activity; a.Misses != 0 || !a.Missed.IsZero() {
		t.Errorf("the one that collected it: %+v", a)
	}
	_, err := c.Fetch(ctx, loader, logsBilling, m1, limit)
	want(t, "fetch what was missed", err, model.ErrSettled)
	want(t, "acknowledge what was missed", c.Acknowledge(ctx, loader, logsBilling, m1, fp1, limit), model.ErrSettled)
	_, err = c.Fetch(ctx, site2, logsArchive, m1, limit)
	want(t, "fetch again what is gone", err, model.ErrSettled)
	want(t, "acknowledge it again", c.Acknowledge(ctx, site2, logsArchive, m1, fp1, limit), nil)

	reclaim(t, c, now.Add(1000*day), 101, missed{logsBilling: 1, logsArchive: 1, usageLoad: 1}, k2, k3)

	// The same content published again is a new message, and must be sent again.
	if held, err := c.StageHeld(ctx, stageRequest(site1, fp1, ""), catalogue.ShortcutServer); held || err != nil {
		t.Errorf("StageHeld = %v, %v, though it is gone", held, err)
	}
}

// Without deadlines, what nobody will miss goes first, however new, and then the
// oldest.
func reclaimingOrder(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	done := func(m string, fp model.Fingerprint) {
		t.Helper()
		want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
		want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
	}
	_, k1, _ := publishAt(t, c, logs, now)
	_, k2, _ := publishAt(t, c, logs, now)
	fp3, k3, m3 := publishAt(t, c, logs, now.Add(day))
	fp4, k4, m4 := publishAt(t, c, logs, now.Add(2*day))
	_, _, m5 := publishAt(t, c, logs, now.Add(3*day))
	done(m3, fp3)
	done(m4, fp4)

	at := now.Add(12 * day)
	stats, err := c.Statistics(ctx, "", at)
	want(t, "statistics", err, nil)
	if stats.HeldBytes != 500 || stats.Reclaimable != 200 || stats.ReclaimableAtLoss != 200 {
		t.Errorf("%d bytes held, of which %d and %d can be reclaimed", stats.HeldBytes, stats.Reclaimable, stats.ReclaimableAtLoss)
	}
	cannotReclaim(t, c, at, 401)
	reclaim(t, c, at, 1, nil, k3)
	reclaim(t, c, at, 101, missed{logsArchive: 1, logsBilling: 1}, k4, k1)
	reclaim(t, c, at, 100, missed{logsArchive: 1, logsBilling: 1}, k2)
	wantPending(t, c, logsArchive, m5)
}

// limits changes the retention of a channel. With a most of 0, there is no limit.
func limits(t *testing.T, c catalogue.Catalogue, ref model.ChannelRef, least, most int) {
	t.Helper()
	changeChannel(t, c, ref, func(ch *catalogue.Channel) {
		if ch.Retention = (catalogue.Retention{MinDays: least}); most > 0 {
			ch.MaxDays = &most
		}
	})
}

// What somebody is owed goes in the order of the deadlines, once its guarantee is
// over, but after everything that nobody is owed.
func reclaimingByDeadline(t *testing.T, c catalogue.Catalogue) {
	limits(t, c, logs, 0, 40)
	limits(t, c, usage, 5, 20)
	fp1, k1, m1 := publishAt(t, c, logs, now.Add(9*day)) // due on day 9, because everybody has it
	_, k2, _ := publishAt(t, c, logs, now.Add(day))      // 41
	_, k3, _ := publishAt(t, c, usage, now.Add(2*day))   // 22
	_, k4, _ := publishAt(t, c, usage, now.Add(6*day))   // 26, but guaranteed until day 11
	both := file()                                       // 41 and 21, so what counts is 41
	k5 := stage(t, c, site1, both, "")
	r := request(site1, both, logs, usage)
	r.At = now.Add(day)
	publish(t, c, r)
	collect(t, c, m1, fp1)
	fp6, k6, m6 := publishAt(t, c, logs, now.Add(8*day)) // only one of the two has it, so 48
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m6, fp6, now), nil)

	at := now.Add(10 * day)
	reclaim(t, c, at, 1, nil, k1)
	reclaim(t, c, at, 1, missed{usageLoad: 1}, k3)
	reclaim(t, c, at, 101, missed{logsArchive: 2, logsBilling: 2, usageLoad: 1}, k2, k5)
	reclaim(t, c, now.Add(11*day), 1, missed{usageLoad: 1}, k4)
	reclaim(t, c, now.Add(11*day), 1, missed{logsBilling: 1}, k6)

	// The same file can be done with in one channel, and owed in another.
	both = file()
	k7 := stage(t, c, site1, both, "") // due on day 0 in one, and 20 in the other
	ms := publish(t, c, request(site1, both, logs, usage))
	collect(t, c, ms[0].Message, both)
	_, k8, _ := publishAt(t, c, usage, now.Add(-day)) // 19
	reclaim(t, c, at, 1, missed{usageLoad: 1}, k8)
	reclaim(t, c, at, 1, missed{usageLoad: 1}, k7)

	// Work that is queued again is owed again.
	makeQueue(t, c)
	fp9, k9, m9 := publishAt(t, c, logs, now) // due on day 40, and not 0
	collect(t, c, m9, fp9)
	want(t, "finish", c.FinishWork(ctx, loader, claim(t, c, loader, "", m9).Item, nil, now), nil)
	_, k10, _ := publishAt(t, c, usage, now)
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m9, now), nil)
	reclaim(t, c, at, 1, missed{usageLoad: 1}, k10)
	reclaim(t, c, at, 1, missed{jobs: 1}, k9)
}

// collect acknowledges a message in the logs channel for both of its
// subscriptions.
func collect(t *testing.T, c catalogue.Catalogue, m string, fp model.Fingerprint) {
	t.Helper()
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
}

// Without a deadline, a file that everybody has is due when its guarantee ends,
// and one that somebody waits for is the last to go.
func reclaimingWithoutDeadline(t *testing.T, c catalogue.Catalogue) {
	limits(t, c, logs, 10, 0)
	limits(t, c, usage, 1, 60)
	fp1, k1, m1 := publishAt(t, c, logs, now.Add(8*day)) // due on day 18
	fp2, k2, m2 := publishAt(t, c, logs, now)            // 10
	_, k3, _ := publishAt(t, c, logs, now)               // 10, but it is waited for
	fp4, k4, m4 := publishAt(t, c, logs, now.Add(9*day)) // 19
	_, k5, _ := publishAt(t, c, usage, now.Add(-41*day)) // 19 as well, and waited for
	_, k6, _ := publishAt(t, c, usage, now.Add(-40*day)) // 20
	collect(t, c, m1, fp1)
	collect(t, c, m2, fp2)
	collect(t, c, m4, fp4)

	at := now.Add(18*day + time.Hour)
	reclaim(t, c, at, 1, nil, k2) // 8 days past its minimum, which beats 1 day before a maximum
	reclaim(t, c, at, 1, nil, k1)
	reclaim(t, c, at, 1, missed{usageLoad: 1}, k5)
	reclaim(t, c, at.Add(day), 1, nil, k4)
	reclaim(t, c, at.Add(day), 1, missed{usageLoad: 1}, k6)
	reclaim(t, c, at.Add(day), 1, missed{logsArchive: 1, logsBilling: 1}, k3)

	// How long it has been due is what counts, and not how old it is.
	limits(t, c, usage, 1, 0)
	_, k7, _ := publishAt(t, c, logs, now)             // due on day 10, and waited for
	_, k8, _ := publishAt(t, c, usage, now.Add(5*day)) // due on day 6
	reclaim(t, c, now.Add(11*day), 1, missed{usageLoad: 1}, k8)
	reclaim(t, c, now.Add(11*day), 1, missed{logsArchive: 1, logsBilling: 1}, k7)

	limits(t, c, usage, 1, 60)
	// If anybody waits for it in a channel without a deadline, it is the last.
	both := file()
	k9 := stage(t, c, site1, both, "")
	publish(t, c, request(site1, both, logs, usage))
	fp, k10, m10 := publishAt(t, c, logs, now.Add(5*day))
	collect(t, c, m10, fp)
	_, k11, _ := publishAt(t, c, usage, now.Add(5*day))
	reclaim(t, c, now.Add(15*day), 101, missed{usageLoad: 1}, k10, k11)
	reclaim(t, c, now.Add(15*day), 1, missed{logsArchive: 1, logsBilling: 1, usageLoad: 1}, k9)

	// Otherwise it is due when the later of the two is.
	both = file()
	k12 := stage(t, c, site1, both, "")
	ms := publish(t, c, request(site1, both, logs, usage))
	collect(t, c, ms[0].Message, both)
	_, k13, _ := publishAt(t, c, usage, now.Add(-day))
	reclaim(t, c, now.Add(15*day), 1, missed{usageLoad: 1}, k13)
	reclaim(t, c, now.Add(15*day), 1, missed{usageLoad: 1}, k12)
	limits(t, c, usage, 1, 8)
	both = file()
	k12 = stage(t, c, site1, both, "") // due on day 8 in one, and 10 in the other
	ms = publish(t, c, request(site1, both, logs, usage))
	collect(t, c, ms[0].Message, both)
	_, k13, _ = publishAt(t, c, usage, now.Add(day)) // 9
	reclaim(t, c, now.Add(10*day), 1, missed{usageLoad: 1}, k13)
	reclaim(t, c, now.Add(10*day), 1, missed{usageLoad: 1}, k12)

	// Of those due at the same moment, the first to be published goes first.
	limits(t, c, logs, 0, 20)
	limits(t, c, usage, 0, 20)
	for _, order := range [][2]model.ChannelRef{{logs, usage}, {usage, logs}} {
		_, k14, _ := publishAt(t, c, order[0], now)
		_, k15, _ := publishAt(t, c, order[1], now)
		for i, k := range []content.Key{k14, k15} {
			lost := missed{usageLoad: 1}
			if order[i] == logs {
				lost = missed{logsArchive: 1, logsBilling: 1}
			}
			reclaim(t, c, now.Add(12*day), 1, lost, k)
		}
	}
}

// There may be far more in a channel than is read at a time, with nothing to
// give up among the first.
func reclaimingMany(t *testing.T, c catalogue.Catalogue) {
	most := 30
	setRetention(t, c, catalogue.Retention{MinDays: 1, MaxDays: &most})
	var ks []content.Key
	for i := range 250 {
		// Some are published at the same moment.
		fp, k, _ := publishAt(t, c, logs, now.Add(time.Duration(i/7)*time.Minute))
		if ks = append(ks, k); i%3 == 0 {
			stage(t, c, site2, fp, "") // so that it must stay
			ks = ks[:len(ks)-1]
		}
	}
	at := now.Add(2 * day)
	cannotReclaim(t, c, at, int64(100*len(ks)+1))
	reclaim(t, c, at, 100, missed{logsArchive: 1, logsBilling: 1}, ks[0])
	reclaim(t, c, at, 14900, missed{logsArchive: 149, logsBilling: 149}, ks[1:150]...)
	reclaim(t, c, at, 1, missed{logsArchive: 1, logsBilling: 1}, ks[150])
}

// A file in several places goes only when all of them allow it.
func reclaimingShared(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	fp := file()
	k := stage(t, c, site1, fp, "")
	publish(t, c, request(site1, fp, logs, usage)) // usage has 14 days
	cannotReclaim(t, c, now.Add(14*day-time.Millisecond), 1)
	stage(t, c, site2, fp, "")
	cannotReclaim(t, c, now.Add(14*day), 1)
	want(t, "unstage", c.Unstage(ctx, site2, fp), nil)
	reclaim(t, c, now.Add(14*day), 1, missed{logsArchive: 1, logsBilling: 1, usageLoad: 1}, k)
}

// At its deadline a file goes, whoever wants it.
func deadlines(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	twenty := 20
	fp := file()
	k := stage(t, c, site1, fp, "")
	ms := publish(t, c, request(site1, fp, logs, usage))
	want(t, "collected", c.Acknowledge(ctx, site2, logsArchive, ms[0].Message, fp, now), nil)
	_, k2, m2 := publishAt(t, c, logs, now.Add(day))
	shred(t, c, now.Add(1000*day), nil, time.Time{})
	setRetention(t, c, catalogue.Retention{MinDays: 20, MaxDays: &twenty})
	w := claim(t, c, loader, "", ms[0].Message)
	want(t, "requeue", c.Requeue(ctx, loader, jobs, ms[0].Message, now.Add(19*day)), nil)
	if w, _, _ = c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: jobs, At: now.Add(19 * day)}); w.Message != ms[0].Message {
		t.Fatalf("claimed %+v", w)
	}

	deadline := now.Add(20 * day)
	if s := get(t, c, logsBilling); !s.FirstLoss().Equal(deadline) || !s.Deadline().Equal(deadline) {
		t.Errorf("first loss at %s, and deadline at %s", s.FirstLoss(), s.Deadline())
	}
	if s := get(t, c, jobs); !s.FirstLoss().Equal(deadline) { // though both have longer in the queue
		t.Errorf("first loss of the queue is at %s", s.FirstLoss())
	}
	shred(t, c, deadline.Add(-time.Millisecond), nil, deadline)
	// The other channel still needs the content.
	shred(t, c, deadline, missed{logsBilling: 1, jobs: 1}, deadline.Add(day))
	want(t, "finish what was shredded", c.FinishWork(ctx, loader, w.Item, nil, deadline), model.ErrSettled)
	want(t, "requeue what was shredded", c.Requeue(ctx, loader, jobs, ms[0].Message, deadline), model.ErrSettled)
	_, err := c.Fetch(ctx, site2, logsArchive, ms[0].Message, deadline)
	want(t, "fetch what was shredded, but is held for another channel", err, model.ErrSettled)
	_, err = c.Fetch(ctx, loader, usageLoad, ms[1].Message, deadline)
	want(t, "fetch it from the other", err, nil)
	wantPending(t, c, logsBilling, m2)
	shred(t, c, deadline.Add(day), missed{logsArchive: 1, logsBilling: 1, jobs: 1}, time.Time{}, k2)
	reclaim(t, c, deadline.Add(day), 100, missed{usageLoad: 1}, k)
}

func retentionOfWork(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	fp, k, m := publishAt(t, c, logs, now)
	for _, s := range []struct {
		by  model.AccountRef
		ref model.SubscriptionRef
	}{{site2, logsArchive}, {loader, logsBilling}} { // so that only the queue is left
		want(t, "acknowledge", c.Acknowledge(ctx, s.by, s.ref, m, fp, now), nil)
	}
	claimAt := func(at time.Time) catalogue.Work {
		t.Helper()
		w, ok, err := c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: jobs, At: at})
		if err != nil || !ok || w.Message != m {
			t.Fatalf("Claim = %+v, %v, %v", w, ok, err)
		}
		return w
	}

	// Its time starts again when it is claimed, and when it is queued again.
	a := claimAt(now.Add(9 * day))
	cannotReclaim(t, c, now.Add(19*day-time.Millisecond), 1)
	if b := get(t, c, jobs).Backlog; !b.OldestClaim.Equal(now.Add(9*day)) || !b.Since.IsZero() || b.Claimed != 1 {
		t.Errorf("while claimed: %+v", b)
	}
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m, now.Add(18*day)), nil)
	want(t, "requeue again", c.Requeue(ctx, loader, jobs, m, now.Add(19*day)), nil) // which changes nothing
	cannotReclaim(t, c, now.Add(28*day-time.Millisecond), 1)
	if b := get(t, c, jobs).Backlog; !b.Since.Equal(now.Add(18*day)) || !b.Oldest.Equal(now) || !b.OldestClaim.IsZero() {
		t.Errorf("after requeueing: %+v", b)
	}
	b := claimAt(now.Add(27 * day))
	cannotReclaim(t, c, now.Add(37*day-time.Millisecond), 1)
	reclaim(t, c, now.Add(37*day), 1, missed{jobs: 1}, k)
	wantWork(t, c, loader)
	want(t, "finish what was given up", c.FinishWork(ctx, loader, b.Item, nil, now.Add(37*day)), model.ErrSettled)
	want(t, "finish what was requeued", c.FinishWork(ctx, loader, a.Item, nil, now.Add(37*day)), model.ErrNotFound)
	_, err := c.FetchWork(ctx, loader, b.Item, now.Add(37*day))
	want(t, "fetch what was given up", err, model.ErrNotFound)
	want(t, "requeue what was given up", c.Requeue(ctx, loader, jobs, m, now.Add(37*day)), model.ErrSettled)

	// Finished work can be done again for as long as its content lasts.
	fp, k, m = publishAt(t, c, logs, now)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
	want(t, "finish", c.FinishWork(ctx, loader, claimAt(now).Item, nil, now), nil)
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m, now.Add(time.Hour)), nil)
	cannotReclaim(t, c, now.Add(2*day), 1)
	want(t, "finish", c.FinishWork(ctx, loader, claimAt(now.Add(2*day)).Item, nil, now.Add(2*day)), nil)
	cannotReclaim(t, c, now.Add(10*day-time.Millisecond), 1)
	reclaim(t, c, now.Add(10*day), 1, nil, k)
	want(t, "requeue what is gone", c.Requeue(ctx, loader, jobs, m, now.Add(11*day)), model.ErrSettled)
}

// The guarantee holds whoever has collected a file, or if there is nobody to.
func guarantee(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	fp, k, m := publishAt(t, c, logs, now)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
	cannotReclaim(t, c, now.Add(10*day-time.Millisecond), 1)
	reclaim(t, c, now.Add(10*day), 1, nil, k)

	want(t, "publisher", c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: quiet, Publisher: "p"}, About: why,
		Accounts: []model.AccountRef{site1}, Created: by}), nil)
	_, k, _ = publishAt(t, c, quiet, now)
	cannotReclaim(t, c, now.Add(14*day-time.Millisecond), 1)
	reclaim(t, c, now.Add(14*day), 1, nil, k)
}

// With no minimum, a file can go at once, but only if its space is needed.
func noMinimum(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{})
	_, _, m := publishAt(t, c, logs, now)
	shred(t, c, now.Add(1000*day), nil, time.Time{})
	wantPending(t, c, logsArchive, m)
	s := get(t, c, logsArchive)
	if s.Health(now.Add(7*day)) != catalogue.Current || s.Health(now.Add(7*day+time.Second)) != catalogue.Late || !s.FirstLoss().Equal(now) {
		t.Errorf("it is late after %s, and its first loss at %s", s.Retention.AlertAfter(), s.FirstLoss())
	}
	five := 5
	setRetention(t, c, catalogue.Retention{MaxDays: &five})
	s = get(t, c, logsArchive)
	if s.Health(now.Add(60*time.Hour)) != catalogue.Current || s.Health(now.Add(60*time.Hour+time.Second)) != catalogue.Late {
		t.Errorf("it is late after %s", s.Retention.AlertAfter())
	}
	_, k, _ := publishAt(t, c, logs, now)
	reclaim(t, c, now, 101, missed{logsArchive: 2, logsBilling: 2}, k, held(t, c, m))
}

// held returns the key of a message's content.
func held(t *testing.T, c catalogue.Catalogue, message string) content.Key {
	t.Helper()
	m, err := c.GetMessage(ctx, logs, message)
	want(t, "get message", err, nil)
	return m.Content
}

func activity(t *testing.T, c catalogue.Catalogue) {
	at := func(n int) time.Time { return now.Add(time.Duration(n) * time.Minute) }
	fp1, _, m1 := publishAt(t, c, logs, at(0))
	fp2, _, m2 := publishAt(t, c, logs, at(1))
	p, err := c.GetPublisher(ctx, model.PublisherRef{ChannelRef: logs, Publisher: "sites"})
	if err != nil || !p.LastPublished.Equal(at(1)) || p.Messages != 2 || p.Bytes != 200 {
		t.Errorf("publisher is %+v, %v", p, err)
	}
	check := func(what string, f, a time.Time, n int64) {
		t.Helper()
		if got := get(t, c, logsArchive).Activity; !got.Fetched.Equal(f) || !got.Acknowledged.Equal(a) || got.Acknowledgements != n {
			t.Errorf("%s: %+v", what, got)
		}
	}
	never := time.Time{}
	check("at first", never, never, 0)
	_, err = c.Fetch(ctx, site2, logsArchive, m1, at(5))
	want(t, "fetch", err, nil)
	check("fetched", at(5), never, 0)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m1, fp1, at(6)), nil)
	want(t, "acknowledge again", c.Acknowledge(ctx, site2, logsArchive, m1, fp1, at(7)), nil)
	check("acknowledged", at(5), at(6), 1)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m2, fp2, at(3)), nil) // clocks can go back
	check("another", at(5), at(6), 2)
	if got, err := c.Collections(ctx, logsArchive, 9); err != nil || len(got) != 2 || !got[0].Equal(at(3)) || !got[1].Equal(at(6)) {
		t.Errorf("Collections = %v, %v", got, err)
	}
	if got, err := c.Collections(ctx, logsArchive, 1); err != nil || len(got) != 1 {
		t.Errorf("Collections = %v, %v", got, err)
	}
	_, err = c.Collections(ctx, model.SubscriptionRef{ChannelRef: logs, Subscription: "x"}, 1)
	want(t, "collections of nothing", err, model.ErrNotFound)

	// Work counts in the same way.
	makeQueue(t, c)
	_, _, m := publishAt(t, c, logs, at(8))
	w := claim(t, c, loader, "", m)
	_, err = c.FetchWork(ctx, loader, w.Item, at(9))
	want(t, "fetch work", err, nil)
	for range 2 {
		want(t, "finish", c.FinishWork(ctx, loader, w.Item, nil, at(10)), nil)
	}
	if got := get(t, c, jobs).Activity; !got.Fetched.Equal(at(9)) || !got.Acknowledged.Equal(at(10)) || got.Acknowledgements != 1 {
		t.Errorf("queue: %+v", got)
	}
}

func texts(t *testing.T, c catalogue.Catalogue, s catalogue.Subject) (out []string) {
	t.Helper()
	ns, err := c.ListNotes(ctx, s, "", 100)
	want(t, "notes on "+s.String(), err, nil)
	for _, n := range ns {
		out = append(out, n.Author+": "+n.Text)
	}
	return out
}

func notes(t *testing.T, c catalogue.Catalogue) {
	subjects := []catalogue.Subject{{Channel: logs}, {Channel: logs, Publisher: "sites"}, {Channel: logs, Subscription: "archive"}, {Channel: audit}}
	add := func(s catalogue.Subject, text string) (catalogue.Note, error) {
		return c.AddNote(ctx, s, catalogue.Note{At: now, Author: "x/y", Text: text})
	}
	for i := range 3 {
		for _, s := range subjects {
			n, err := add(s, fmt.Sprintf("%s %d\nmore", s, i))
			if err != nil || n.ID == "" || !n.At.Equal(now) || n.Author != "x/y" {
				t.Errorf("AddNote = %+v, %v", n, err)
			}
		}
	}
	for _, s := range subjects {
		w := []string{fmt.Sprintf("x/y: %s 2\nmore", s), fmt.Sprintf("x/y: %s 1\nmore", s), fmt.Sprintf("x/y: %s 0\nmore", s)}
		if got := texts(t, c, s); !slices.Equal(got, w) {
			t.Errorf("notes on %s are %q", s, got)
		}
		first, err := c.ListNotes(ctx, s, "", 2)
		want(t, "first page", err, nil)
		rest, err := c.ListNotes(ctx, s, first[1].ID, 2)
		if err != nil || len(rest) != 1 || rest[0].Text != fmt.Sprintf("%s 0\nmore", s) {
			t.Errorf("second page is %+v, %v", rest, err)
		}
	}
	_, err := add(subjects[0], " \n")
	want(t, "empty note", err, model.ErrInvalid)
	_, err = add(subjects[0], strings.Repeat("x", catalogue.MaxNote+1))
	want(t, "long note", err, model.ErrInvalid)
	for _, s := range []catalogue.Subject{{Channel: channel("isp/x")}, {Channel: logs, Publisher: "x"}, {Channel: logs, Subscription: "x"}} {
		_, err = add(s, "x")
		want(t, "note on nothing", err, model.ErrNotFound)
		_, err = c.ListNotes(ctx, s, "", 1)
		want(t, "notes on nothing", err, model.ErrNotFound)
	}
	_, err = c.ListNotes(ctx, subjects[0], "rubbish", 1)
	want(t, "notes after rubbish", err, model.ErrNotFound)
}

func automaticNotes(t *testing.T, c catalogue.Catalogue) {
	who := catalogue.Created{At: now.Add(time.Hour), By: "it/alice"}
	ch, err := c.GetChannel(ctx, logs)
	want(t, "get", err, nil)
	ch.Contact, ch.MinDays = "Bob", 7
	want(t, "change", c.UpdateChannel(ctx, ch, who), nil)
	want(t, "refused change", c.UpdateChannel(ctx, ch, who), model.ErrStale)
	ch.Version++
	want(t, "change nothing", c.UpdateChannel(ctx, ch, who), nil)
	ch.Contact, ch.Version = "", ch.Version+1
	want(t, "change back", c.UpdateChannel(ctx, ch, who), nil)
	w := []string{`panama: Changed by it/alice: contact was "Bob".`, `panama: Changed by it/alice: contact was empty; minimum days was "14".`}
	if got := texts(t, c, catalogue.Subject{Channel: logs}); !slices.Equal(got, w) {
		t.Errorf("notes on the channel are %q", got)
	}

	p, err := c.GetPublisher(ctx, model.PublisherRef{ChannelRef: logs, Publisher: "sites"})
	want(t, "get", err, nil)
	hours := 25.0
	p.ExpectedGapHours, p.Accounts = &hours, []model.AccountRef{site2}
	want(t, "change", c.UpdatePublisher(ctx, p, who), nil)
	got := texts(t, c, catalogue.Subject{Channel: logs, Publisher: "sites"})
	if len(got) != 1 || !strings.Contains(got[0], "expected gap in hours was empty") || !strings.Contains(got[0], "account isp/site1 was removed") {
		t.Errorf("notes on the publisher are %q", got)
	}

	s := get(t, c, logsArchive)
	s.Team, s.ReviewBy, s.Accounts = "New", review, append(s.Accounts, loader)
	want(t, "change", c.UpdateSubscription(ctx, s, who), nil)
	w = []string{`panama: Changed by it/alice: team was "Tests"; review date was empty; account ` + loader.String() + ` was added.`}
	if got := texts(t, c, catalogue.Subject{Channel: logs, Subscription: "archive"}); !slices.Equal(got, w) {
		t.Errorf("notes on the subscription are %q, want %q", got, w)
	}
}

func silenceAndReviews(t *testing.T, c catalogue.Catalogue) {
	about := catalogue.Subject{Channel: logs, Subscription: "archive"}
	n := func(text string) catalogue.Note { return catalogue.Note{At: now, Author: "x/y", Text: text} }
	until := now.Add(7 * day)
	want(t, "silence", c.Silence(ctx, logsArchive, until, n("being fixed")), nil)
	if s := get(t, c, logsArchive); !s.SilencedUntil.Equal(until) || !s.Silenced(now) || s.Silenced(until) || s.Version != 1 {
		t.Errorf("silenced: %+v", s)
	}
	want(t, "no reason", c.Silence(ctx, logsArchive, time.Time{}, n("")), model.ErrInvalid)
	want(t, "silence nothing", c.Silence(ctx, model.SubscriptionRef{ChannelRef: logs, Subscription: "x"}, until, n("x")), model.ErrNotFound)
	if !get(t, c, logsArchive).Silenced(now) {
		t.Error("a refused request ended the silence")
	}
	want(t, "end it", c.Silence(ctx, logsArchive, time.Time{}, n("fixed")), nil)
	if s := get(t, c, logsArchive); !s.SilencedUntil.IsZero() {
		t.Errorf("no longer silenced: %+v", s)
	}

	want(t, "reconfirm as a stranger", c.Reconfirm(ctx, stranger, logsArchive, review, n("x")), model.ErrNotSubscriber)
	want(t, "reconfirm", c.Reconfirm(ctx, site2, logsArchive, review, n("still needed")), nil)
	if s := get(t, c, logsArchive); !s.ReviewBy.Equal(review) || s.Version != 2 || s.ReviewDue(review.Add(-time.Second)) || !s.ReviewDue(review) {
		t.Errorf("reconfirmed: %+v", s)
	}
	want(t, "administrator", c.MakeAdministrator(ctx, stranger, by), nil)
	want(t, "reconfirm as an administrator", c.Reconfirm(ctx, stranger, logsArchive, time.Time{}, n("no more reviews")), nil)
	if s := get(t, c, logsArchive); !s.ReviewBy.IsZero() || s.ReviewDue(review) {
		t.Errorf("not to be reviewed: %+v", s)
	}
	w := []string{"x/y: no more reviews", "x/y: still needed", "x/y: fixed", "x/y: being fixed"}
	if got := texts(t, c, about); !slices.Equal(got, w) {
		t.Errorf("notes are %q", got)
	}
}

func seen(t *testing.T, c catalogue.Catalogue) {
	want(t, "secret", c.CreateCredential(ctx, catalogue.Credential{Account: site2, ID: "k", Title: "T", Created: by}), nil)
	see := func(at time.Time) {
		t.Helper()
		want(t, "seen", c.Seen(ctx, catalogue.Sightings{
			Subscriptions: map[model.SubscriptionRef]time.Time{logsArchive: at, {ChannelRef: logs, Subscription: "x"}: at},
			Accounts:      map[model.AccountRef]time.Time{site2: at, account("isp/x"): at},
			Credentials:   map[string]time.Time{"k": at, "x": at},
		}), nil)
	}
	check := func(w time.Time) {
		t.Helper()
		a, err := c.GetAccount(ctx, site2)
		want(t, "account", err, nil)
		ks, err := c.ListCredentials(ctx, site2)
		want(t, "credentials", err, nil)
		if s := get(t, c, logsArchive); !s.Activity.Seen.Equal(w) || !a.LastSeen.Equal(w) || !ks[0].LastUsed.Equal(w) || a.Version != 1 || s.Version != 1 {
			t.Errorf("seen: %s, %s, %s; want %s", s.Activity.Seen, a.LastSeen, ks[0].LastUsed, w)
		}
	}
	check(time.Time{})
	see(now)
	check(now)
	see(now.Add(-time.Hour))
	check(now)
	see(now.Add(time.Hour))
	check(now.Add(time.Hour))
	if s := get(t, c, logsBilling); !s.Activity.Seen.IsZero() {
		t.Errorf("somebody else was seen at %s", s.Activity.Seen)
	}
	want(t, "nothing", c.Seen(ctx, catalogue.Sightings{}), nil)
}

func accountSubscriptions(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	publishAt(t, c, logs, now)
	list := func(p catalogue.Page, w ...model.SubscriptionRef) {
		t.Helper()
		got, err := c.ListAccountSubscriptions(ctx, loader, p)
		var refs []model.SubscriptionRef
		for _, s := range got {
			refs = append(refs, s.SubscriptionRef)
		}
		if err != nil || !slices.Equal(refs, w) {
			t.Errorf("after %q: %v, %v; want %v", p.After, refs, err, w)
		}
	}
	list(catalogue.Page{Limit: 9}, usageLoad, logsBilling, jobs)
	list(catalogue.Page{Limit: 2}, usageLoad, logsBilling)
	list(catalogue.Page{After: logsBilling.String(), Limit: 2}, jobs)
	got, err := c.ListAccountSubscriptions(ctx, loader, catalogue.Page{Limit: 9})
	if err != nil || got[1].Backlog.Messages != 1 || len(got[1].Accounts) != 1 || got[1].Retention.MinDays != 14 {
		t.Errorf("list has %+v, %v", got, err)
	}
	if got, err := c.ListAccountSubscriptions(ctx, site1, catalogue.Page{Limit: 9}); err != nil || len(got) != 0 {
		t.Errorf("a publisher has %v, %v", got, err)
	}
	_, err = c.ListAccountSubscriptions(ctx, account("isp/x"), catalogue.Page{Limit: 1})
	want(t, "nobody", err, model.ErrNotFound)
}

func statistics(t *testing.T, c catalogue.Catalogue) {
	fp, _, m := publishAt(t, c, logs, now)
	publishAt(t, c, logs, now.Add(time.Minute))
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	stage(t, c, site1, file(), "")
	stage(t, c, site1, file(), "")
	want(t, "certificate", c.CreateCredential(ctx, catalogue.Credential{Account: loader, ID: "k", Title: "T", Created: by,
		Certificate: &catalogue.Certificate{Pinned: []byte("x"), Expires: now.Add(day)}}), nil)

	all, err := c.Statistics(ctx, "", now)
	want(t, "statistics", err, nil)
	if len(all.Staging) != 1 || all.Staging[0].Account != site1 || all.Staging[0].Files != 2 || all.Staging[0].Bytes != 200 || !all.Staging[0].Oldest.Equal(now) {
		t.Errorf("staging is %+v", all.Staging)
	}
	if len(all.Certificates) != 1 || all.Certificates[0].Account != loader || !all.Certificates[0].Expires.Equal(now.Add(day)) || all.HeldBytes != 400 {
		t.Errorf("certificates are %+v, and %d bytes are held", all.Certificates, all.HeldBytes)
	}
	// Every record must be the same as when it is asked for by itself.
	readers := 0
	for _, x := range all.Channels {
		w, err := c.GetChannel(ctx, x.ChannelRef)
		readers += x.Readers
		same(t, x.String(), x, err, w, channelAt)
	}
	for _, x := range all.Publishers {
		w, err := c.GetPublisher(ctx, x.PublisherRef)
		w.Accounts = nil
		same(t, x.String(), x, err, w, publisherAt)
	}
	for _, x := range all.Subscriptions {
		w, err := c.GetSubscription(ctx, x.SubscriptionRef)
		w.Accounts = nil
		same(t, x.String(), x, err, w, subscriptionAt)
	}
	if len(all.Channels) != 4 || len(all.Publishers) < 4 || len(all.Subscriptions) != readers || readers == 0 {
		t.Errorf("%d channels, %d publishers, %d subscriptions, %d readers", len(all.Channels), len(all.Publishers), len(all.Subscriptions), readers)
	}

	isp, err := c.Statistics(ctx, "isp", now)
	want(t, "statistics of a group", err, nil)
	if len(isp.Channels) != 3 || len(isp.Certificates) != 0 || len(isp.Staging) != 1 || slices.ContainsFunc(isp.Subscriptions, func(s catalogue.Subscription) bool { return s.Group != "isp" }) ||
		slices.ContainsFunc(isp.Publishers, func(p catalogue.Publisher) bool { return p.Group != "isp" }) {
		t.Errorf("the group has %+v", isp)
	}
	_, err = c.Statistics(ctx, "x", now)
	want(t, "statistics of nothing", err, model.ErrNotFound)
}
