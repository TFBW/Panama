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

func expire(t *testing.T, c catalogue.Catalogue, at time.Time, want map[model.SubscriptionRef]int) {
	t.Helper()
	if got, err := c.Expire(ctx, at); err != nil || !maps.Equal(got, want) {
		t.Errorf("Expire at %s = %v, %v; want %v", at.Sub(now), got, err, want)
	}
}

func garbageAt(t *testing.T, c catalogue.Catalogue, at time.Time, keep time.Duration, want ...content.Key) {
	t.Helper()
	slices.Sort(want)
	got, err := c.TakeGarbage(ctx, at, keep, 100)
	slices.Sort(got)
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("TakeGarbage at %s = %v, %v; want %v", at.Sub(now), got, err, want)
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

func ageLimit(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{Days: 10, EarlyRelease: true})
	fp1, k1, m1 := publishAt(t, c, logs, now)
	_, k2, m2 := publishAt(t, c, logs, now.Add(day))
	_, _, other := publishAt(t, c, usage, now) // which is kept for longer
	want(t, "one is collected", c.Acknowledge(ctx, site2, logsArchive, m1, fp1, now), nil)

	limit := now.Add(10 * day)
	expire(t, c, limit.Add(-time.Millisecond), map[model.SubscriptionRef]int{})
	wantPending(t, c, logsBilling, m1, m2)
	garbageAt(t, c, limit, 0)

	expire(t, c, limit, map[model.SubscriptionRef]int{logsBilling: 1})
	expire(t, c, limit, map[model.SubscriptionRef]int{}) // it is missed only once
	wantPending(t, c, logsBilling, m2)
	wantPending(t, c, logsArchive, m2)
	wantPending(t, c, usageLoad, other)
	garbageAt(t, c, limit, 0, k1)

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

	expire(t, c, now.Add(11*day), map[model.SubscriptionRef]int{logsBilling: 1, logsArchive: 1})
	garbageAt(t, c, now.Add(11*day), 0, k2)

	// The same content published again is a new message, and must be sent again.
	if held, err := c.StageHeld(ctx, stageRequest(site1, fp1, ""), catalogue.ShortcutServer); held || err != nil {
		t.Errorf("StageHeld = %v, %v, though it is gone", held, err)
	}
}

func ageLimitOfWork(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	setRetention(t, c, catalogue.Retention{Days: 10, EarlyRelease: true})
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
	none, one := map[model.SubscriptionRef]int{}, map[model.SubscriptionRef]int{jobs: 1}

	// A claim makes the limit start again, and so does queueing again.
	a := claimAt(now.Add(9 * day))
	expire(t, c, now.Add(18*day), none)
	garbageAt(t, c, now.Add(18*day), 0)
	if b := get(t, c, jobs).Backlog; !b.OldestClaim.Equal(now.Add(9*day)) || !b.Since.IsZero() || b.Claimed != 1 {
		t.Errorf("while claimed: %+v", b)
	}
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m, now.Add(18*day)), nil)
	want(t, "requeue again", c.Requeue(ctx, loader, jobs, m, now.Add(19*day)), nil) // which changes nothing
	expire(t, c, now.Add(28*day-time.Millisecond), none)
	if b := get(t, c, jobs).Backlog; !b.Since.Equal(now.Add(18*day)) || !b.Oldest.Equal(now) || !b.OldestClaim.IsZero() {
		t.Errorf("after requeueing: %+v", b)
	}
	b := claimAt(now.Add(27 * day))
	expire(t, c, now.Add(37*day-time.Millisecond), none)
	expire(t, c, now.Add(37*day), one)
	wantWork(t, c, loader)
	garbageAt(t, c, now.Add(37*day), 0, k)
	want(t, "finish what expired", c.FinishWork(ctx, loader, b.Item, nil, now.Add(37*day)), model.ErrSettled)
	want(t, "finish what was requeued", c.FinishWork(ctx, loader, a.Item, nil, now.Add(37*day)), model.ErrNotFound)
	_, err := c.FetchWork(ctx, loader, b.Item, now.Add(37*day))
	want(t, "fetch what expired", err, model.ErrNotFound)
	want(t, "requeue what expired", c.Requeue(ctx, loader, jobs, m, now.Add(37*day)), model.ErrSettled)
}

func earlyRelease(t *testing.T, c catalogue.Catalogue) {
	none := map[model.SubscriptionRef]int{}
	collect := func(fp model.Fingerprint, m string) {
		t.Helper()
		want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
		expire(t, c, now, none)
		garbageAt(t, c, now, 0) // the other still wants it
		want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
	}
	fp, k, m := publishAt(t, c, logs, now)
	collect(fp, m)
	garbageAt(t, c, now, 0) // not until Expire says so
	expire(t, c, now, none)
	garbageAt(t, c, now, 0, k)

	setRetention(t, c, catalogue.Retention{Days: 10})
	fp, k, m = publishAt(t, c, logs, now)
	collect(fp, m)
	expire(t, c, now.Add(10*day-time.Millisecond), none)
	garbageAt(t, c, now.Add(10*day), 0)
	expire(t, c, now.Add(10*day), none)
	garbageAt(t, c, now.Add(10*day), 0, k)

	// With nobody to collect it, it is kept for the whole time.
	want(t, "publisher", c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: quiet, Publisher: "p"}, About: why,
		Accounts: []model.AccountRef{site1}, Created: by}), nil)
	_, k, _ = publishAt(t, c, quiet, now)
	expire(t, c, now.Add(14*day-time.Millisecond), none)
	garbageAt(t, c, now.Add(14*day), 0)
	expire(t, c, now.Add(14*day), none)
	garbageAt(t, c, now.Add(14*day), 0, k)
}

// Content is kept for a while after nothing needs it, so that a mistake can be
// put right.
func keptAWhile(t *testing.T, c catalogue.Catalogue) {
	fp := file()
	k := stage(t, c, site1, fp, "")
	want(t, "unstage", c.Unstage(ctx, site1, fp), nil)
	garbageAt(t, c, now, day)
	garbageAt(t, c, now.Add(day-time.Millisecond), day)

	// If it is needed again meanwhile, the time starts again too.
	if held, err := c.StageHeld(ctx, stageRequest(site1, fp, ""), catalogue.ShortcutServer); !held || err != nil {
		t.Fatalf("StageHeld = %v, %v", held, err)
	}
	want(t, "unstage", c.Unstage(ctx, site1, fp), nil)
	garbageAt(t, c, now.Add(2*day), day)
	garbageAt(t, c, now.Add(3*day-time.Millisecond), day)
	garbageAt(t, c, now.Add(3*day), day, k)

	// The same goes for finished work.
	makeQueue(t, c)
	fp, k, m := publishAt(t, c, logs, now)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
	w := claim(t, c, loader, "", m)
	want(t, "finish", c.FinishWork(ctx, loader, w.Item, nil, now), nil)
	expire(t, c, now, map[model.SubscriptionRef]int{})
	garbageAt(t, c, now, day)
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m, now.Add(time.Hour)), nil)
	expire(t, c, now.Add(2*day), map[model.SubscriptionRef]int{})
	garbageAt(t, c, now.Add(2*day), day)
	w = claim(t, c, loader, "", m)
	if _, err := c.FetchWork(ctx, loader, w.Item, now); err != nil {
		t.Errorf("FetchWork: %v", err)
	}
	want(t, "finish", c.FinishWork(ctx, loader, w.Item, nil, now), nil)
	expire(t, c, now.Add(3*day), map[model.SubscriptionRef]int{})
	garbageAt(t, c, now.Add(3*day), 0, k)
	want(t, "requeue what is gone", c.Requeue(ctx, loader, jobs, m, now.Add(3*day)), model.ErrSettled)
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
	ch.Contact, ch.Days = "Bob", 7
	want(t, "change", c.UpdateChannel(ctx, ch, who), nil)
	want(t, "refused change", c.UpdateChannel(ctx, ch, who), model.ErrStale)
	ch.Version++
	want(t, "change nothing", c.UpdateChannel(ctx, ch, who), nil)
	ch.Contact, ch.Version = "", ch.Version+1
	want(t, "change back", c.UpdateChannel(ctx, ch, who), nil)
	w := []string{`panama: Changed by it/alice: contact was "Bob".`, `panama: Changed by it/alice: contact was empty; retention days was "14".`}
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
	want(t, "administrator", c.MakeAdministrator(ctx, stranger), nil)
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
	if err != nil || got[1].Backlog.Messages != 1 || len(got[1].Accounts) != 1 || got[1].Retention.Days != 14 {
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

	all, err := c.Statistics(ctx, "")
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

	isp, err := c.Statistics(ctx, "isp")
	want(t, "statistics of a group", err, nil)
	if len(isp.Channels) != 3 || len(isp.Certificates) != 0 || len(isp.Staging) != 1 || slices.ContainsFunc(isp.Subscriptions, func(s catalogue.Subscription) bool { return s.Group != "isp" }) ||
		slices.ContainsFunc(isp.Publishers, func(p catalogue.Publisher) bool { return p.Group != "isp" }) {
		t.Errorf("the group has %+v", isp)
	}
	_, err = c.Statistics(ctx, "x")
	want(t, "statistics of nothing", err, model.ErrNotFound)
}
