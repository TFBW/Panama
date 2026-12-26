package cataloguetest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

func because(text string) catalogue.Note {
	return catalogue.Note{At: now, Author: "it/admin", Text: text}
}

func wantLastNote(t *testing.T, c catalogue.Catalogue, s catalogue.Subject, author, text string) {
	t.Helper()
	ns, err := c.ListNotes(ctx, s, "", 1)
	if err != nil || len(ns) != 1 || ns[0].Author != author || ns[0].Text != text {
		t.Errorf("the last note is %+v, %v; want %q", ns, err, text)
	}
}

func setStage(t *testing.T, c catalogue.Catalogue, ref model.ChannelRef, s catalogue.Stage) {
	t.Helper()
	ch, err := c.GetChannel(ctx, ref)
	want(t, "get channel", err, nil)
	ch.Stage = s
	want(t, "set stage", c.UpdateChannel(ctx, ch, by), nil)
}

func publisherOf(ch model.ChannelRef, name string) model.PublisherRef {
	return model.PublisherRef{ChannelRef: ch, Publisher: name}
}

func endPublisher(t *testing.T, c catalogue.Catalogue) {
	ps, err := c.ListPublishers(ctx, logs, catalogue.Page{Limit: 9})
	want(t, "list", err, nil)
	fp, _, m := publishAt(t, c, logs, now)
	var ref model.PublisherRef
	for _, p := range ps {
		if slices.Contains(p.Accounts, site1) {
			ref = p.PublisherRef
		}
	}
	want(t, "without a reason", c.EndPublisher(ctx, ref, because(" ")), model.ErrInvalid)
	want(t, "too long a reason", c.EndPublisher(ctx, ref, because(strings.Repeat("x", catalogue.MaxNote))), model.ErrInvalid)
	want(t, "no such publisher", c.EndPublisher(ctx, publisherOf(logs, "x"), because("x")), model.ErrNotFound)
	want(t, "end", c.EndPublisher(ctx, ref, because("Site closed")), nil)
	want(t, "end again", c.EndPublisher(ctx, ref, because("x")), model.ErrEnded)
	wantLastNote(t, c, catalogue.Subject{Channel: logs, Publisher: ref.Publisher}, "it/admin", "Ended: Site closed")

	p, err := c.GetPublisher(ctx, ref)
	if err != nil || !p.Ended.Equal(now) || p.Messages != 1 || p.Version != 2 {
		t.Errorf("the record is %+v, %v", p, err)
	}
	want(t, "change it", c.UpdatePublisher(ctx, p, by), model.ErrEnded)
	want(t, "use its name again", c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: ref, About: why, Accounts: []model.AccountRef{site1}, Created: by}), model.ErrExists)
	if ps, err := c.ListPublishers(ctx, logs, catalogue.Page{Limit: 9}); err != nil || !slices.ContainsFunc(ps, func(p catalogue.Publisher) bool { return p.PublisherRef == ref && !p.Ended.IsZero() }) {
		t.Errorf("it is not listed as ended: %+v, %v", ps, err)
	}
	if s, err := c.Statistics(ctx, "", now); err != nil || slices.ContainsFunc(s.Publishers, func(p catalogue.Publisher) bool { return p.PublisherRef == ref }) {
		t.Errorf("it is still in the statistics: %v", err)
	}

	// What it published can still be collected, but it has no say over it now.
	wantPending(t, c, logsBilling, m)
	want(t, "withdraw", c.Withdraw(ctx, site1, logs, m, because("x")), model.ErrNotPublisher)
	want(t, "collect", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)

	other := file()
	stage(t, c, site1, other, "")
	_, err = c.Publish(ctx, request(site1, other, logs))
	want(t, "publish", err, model.ErrClosed)
	// Another record of the same account does instead, with no need to name it.
	second := publisherOf(logs, "second")
	want(t, "create another", c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: second, About: why, Accounts: []model.AccountRef{site1}, Created: by}), nil)
	publish(t, c, request(site1, other, logs))
	if ok, err := c.Involved(ctx, site1, logs); !ok || err != nil {
		t.Errorf("Involved = %v, %v", ok, err)
	}
	want(t, "end that too", c.EndPublisher(ctx, second, because("x")), nil)
	if ok, err := c.Involved(ctx, site1, logs); ok || err != nil {
		t.Errorf("after all has ended, Involved = %v, %v", ok, err)
	}
	roles, err := c.Roles(ctx, site1)
	if err != nil || slices.Contains(roles, catalogue.Role{Role: "publisher", On: logs.String()}) {
		t.Errorf("roles are %v, %v", roles, err)
	}
}

func endSubscription(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	fp1, k1, m1 := publishAt(t, c, logs, now)
	_, _, m2 := publishAt(t, c, logs, now)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m1, fp1, now), nil)
	want(t, "by a stranger", c.EndSubscription(ctx, site1, logsBilling, because("x")), model.ErrNotSubscriber)
	want(t, "without a reason", c.EndSubscription(ctx, loader, logsBilling, because("")), model.ErrInvalid)
	want(t, "end", c.EndSubscription(ctx, loader, logsBilling, because("We have a new system")), nil)
	want(t, "end again", c.EndSubscription(ctx, loader, logsBilling, because("x")), model.ErrEnded)
	wantLastNote(t, c, catalogue.Subject{Channel: logs, Subscription: "billing"}, "it/admin", "Ended: We have a new system")

	s := get(t, c, logsBilling)
	if !s.Ended.Equal(now) || s.Backlog.Messages != 0 || s.Version != 2 {
		t.Errorf("the record is %+v", s)
	}
	want(t, "change it", c.UpdateSubscription(ctx, s, by), model.ErrEnded)
	want(t, "silence it", c.Silence(ctx, logsBilling, now.Add(day), because("x")), model.ErrEnded)
	want(t, "reconfirm it", c.Reconfirm(ctx, loader, logsBilling, now, because("x")), model.ErrEnded)
	_, err := c.Pending(ctx, loader, logsBilling, "", 1)
	want(t, "list", err, model.ErrClosed)
	_, err = c.Fetch(ctx, loader, logsBilling, m1, now)
	want(t, "fetch", err, model.ErrClosed)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m2, fp1, now), model.ErrClosed)
	if ch, err := c.GetChannel(ctx, logs); err != nil || ch.Readers != 2 {
		t.Errorf("%d readers, %v; want 2", ch.Readers, err)
	}
	mine, err := c.ListAccountSubscriptions(ctx, loader, catalogue.Page{Limit: 9})
	if err != nil || slices.ContainsFunc(mine, func(s catalogue.Subscription) bool { return s.SubscriptionRef == logsBilling }) {
		t.Errorf("it is still among the loader's: %v", err)
	}
	if s, err := c.Statistics(ctx, "", now); err != nil || slices.ContainsFunc(s.Subscriptions, func(s catalogue.Subscription) bool { return s.SubscriptionRef == logsBilling }) {
		t.Errorf("it is still in the statistics: %v", err)
	}
	fp3, _, m3 := publishAt(t, c, logs, now)
	if m, err := c.GetMessage(ctx, logs, m3); err != nil || slices.ContainsFunc(m.Deliveries, func(d catalogue.Delivery) bool { return d.Subscription == "billing" }) {
		t.Errorf("it is still sent files: %+v, %v", m, err)
	}

	// A queue takes back what its workers have, and does not hold on to files.
	w := claim(t, c, loader, "", m1)
	for _, before := range []bool{true, false} {
		if !before {
			want(t, "end the queue", c.EndSubscription(ctx, loader, jobs, because("x")), nil)
		}
		if ok, err := c.Involved(ctx, loader, logs); ok != before || err != nil {
			t.Errorf("Involved = %v, %v; want %v", ok, err, before)
		}
	}
	wantWork(t, c, loader)
	want(t, "finish", c.FinishWork(ctx, loader, w.Item, nil, now), model.ErrSettled)
	_, err = c.FetchWork(ctx, loader, w.Item, now)
	want(t, "fetch work", err, model.ErrNotFound)
	_, _, err = c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: jobs, At: now})
	want(t, "claim", err, model.ErrClosed)
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m1, now), model.ErrClosed)
	want(t, "the last one", c.Acknowledge(ctx, site2, logsArchive, m1, fp1, now), nil)
	cannotReclaim(t, c, now, 1) // because it is guaranteed
	reclaim(t, c, now.Add(14*day), 1, nil, k1)
	want(t, "others are unaffected", c.Acknowledge(ctx, site2, logsArchive, m3, fp3, now), nil)
	if a := get(t, c, jobs).Activity; a.Misses != 0 {
		t.Errorf("what was cancelled counts as missed: %+v", a)
	}
}

func stages(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	fp, k, m := publishAt(t, c, logs, now)
	w := claim(t, c, loader, "", m)
	try := func(s catalogue.Stage, publishing error) {
		t.Helper()
		setStage(t, c, logs, s)
		f := file()
		stage(t, c, site1, f, "")
		_, err := c.Publish(ctx, request(site1, f, logs, usage))
		want(t, string(s)+": publish", err, publishing)
		p := publisherOf(logs, "new-"+string(s))
		want(t, string(s)+": new publisher", c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: p, About: why, Accounts: []model.AccountRef{site2}, Created: by}), publishing)
		x := subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "new-" + string(s)}, site2)
		want(t, string(s)+": new subscription", c.CreateSubscription(ctx, x), publishing)
	}
	try(catalogue.Deprecated, nil)
	try(catalogue.Closed, model.ErrClosed)
	_, err := c.Fetch(ctx, loader, logsBilling, m, now)
	want(t, "fetch from a closed channel", err, nil)
	want(t, "acknowledge on it", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)

	try(catalogue.Archived, model.ErrClosed)
	ch, err := c.GetChannel(ctx, logs)
	want(t, "get channel", err, nil)
	ch.Notice = "Now at https://new"
	want(t, "say where it went", c.UpdateChannel(ctx, ch, by), nil)
	_, listing := c.Pending(ctx, loader, logsBilling, "", 1)
	f := file()
	stage(t, c, site1, f, "")
	_, publishing := c.Publish(ctx, request(site1, f, logs))
	for _, err := range []error{listing, publishing} {
		if w := "no longer in use: channel isp/logs is archived. Now at https://new"; err == nil || err.Error() != w {
			t.Errorf("whoever tries it is told %v, want %q", err, w)
		}
	}
	for _, s := range []model.SubscriptionRef{logsArchive, logsBilling, jobs} {
		if b := get(t, c, s).Backlog; b.Messages != 0 {
			t.Errorf("%s is still owed %+v", s, b)
		}
		_, err := c.Pending(ctx, loader, s, "", 1)
		if s == logsArchive {
			_, err = c.Pending(ctx, site2, s, "", 1)
		}
		want(t, "list "+s.String(), err, model.ErrClosed)
	}
	want(t, "finish work", c.FinishWork(ctx, loader, w.Item, nil, now), model.ErrSettled)
	if s, err := c.Statistics(ctx, "", now); err != nil || slices.ContainsFunc(s.Subscriptions, func(s catalogue.Subscription) bool { return s.ChannelRef == logs }) ||
		slices.ContainsFunc(s.Publishers, func(p catalogue.Publisher) bool { return p.ChannelRef == logs }) {
		t.Errorf("it is still in the statistics: %v", err)
	}
	cannotReclaim(t, c, now, 1) // because it is guaranteed, and the channel could be opened again
	reclaim(t, c, now.Add(14*day), 100, nil, k)

	// It can be opened again, but what was cancelled stays cancelled.
	setStage(t, c, logs, catalogue.Active)
	wantPending(t, c, logsArchive)
	_, _, m = publishAt(t, c, logs, now)
	wantPending(t, c, logsArchive, m)
	wantLastNote(t, c, catalogue.Subject{Channel: logs}, catalogue.Automatic, `Changed by `+by.By+`: stage was "archived".`)

	ch, err = c.GetChannel(ctx, logs)
	want(t, "get", err, nil)
	for what, change := range map[string]func(*catalogue.Channel){
		"no such stage":    func(ch *catalogue.Channel) { ch.Stage = "x" },
		"too long":         func(ch *catalogue.Channel) { ch.Notice = strings.Repeat("x", catalogue.MaxNotice+1) },
		"more than a line": func(ch *catalogue.Channel) { ch.Notice = "a\r\nSet-Cookie: x" },
	} {
		x := ch
		change(&x)
		want(t, what, c.UpdateChannel(ctx, x, by), model.ErrInvalid)
	}
}

func withdraw(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	fp := file()
	k := stage(t, c, site1, fp, "oops.csv")
	r := request(site1, fp, logs, usage)
	ms := publish(t, c, r)
	m, other := ms[0].Message, ms[1].Message
	want(t, "one was quick", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	w := claim(t, c, loader, "", m)

	want(t, "by a subscriber", c.Withdraw(ctx, loader, logs, m, because("x")), model.ErrNotPublisher)
	want(t, "without a reason", c.Withdraw(ctx, site1, logs, m, because("")), model.ErrInvalid)
	want(t, "from the wrong channel", c.Withdraw(ctx, site1, logs, other, because("x")), model.ErrNotFound)
	x := because("Wrong month")
	x.Author = site1.String()
	want(t, "withdraw", c.Withdraw(ctx, site1, logs, m, x), nil)
	want(t, "withdraw again", c.Withdraw(ctx, site1, logs, m, x), model.ErrEnded)
	wantLastNote(t, c, catalogue.Subject{Channel: logs}, site1.String(), fmt.Sprintf("Withdrew oops.csv (message %s): Wrong month", m))

	wantPending(t, c, logsBilling)
	wantWork(t, c, loader)
	_, err := c.Fetch(ctx, loader, logsBilling, m, now)
	want(t, "fetch", err, model.ErrSettled)
	_, err = c.Fetch(ctx, site2, logsArchive, m, now)
	want(t, "fetch again", err, model.ErrSettled)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), model.ErrSettled)
	want(t, "finish", c.FinishWork(ctx, loader, w.Item, nil, now), model.ErrSettled)
	want(t, "requeue", c.Requeue(ctx, loader, jobs, m, now), model.ErrSettled)
	got, err := c.GetMessage(ctx, logs, m)
	if err != nil || got.Kept || !got.Withdrawal.At.Equal(now) || got.Withdrawal.By != site1.String() || got.Withdrawal.Reason != "Wrong month" {
		t.Errorf("the message is %+v, %v", got, err)
	}
	if ch, err := c.GetChannel(ctx, logs); err != nil || ch.Withdrawals != 1 {
		t.Errorf("%d withdrawals, %v", ch.Withdrawals, err)
	}
	if a := get(t, c, logsBilling).Activity; a.Misses != 0 {
		t.Errorf("a withdrawn message counts as missed: %+v", a)
	}

	// The other channel is another matter, and holds on to the content.
	wantPending(t, c, usageLoad, other)
	if ks := takeGarbage(t, c, 9); len(ks) != 0 {
		t.Errorf("took %v, which is needed", ks)
	}
	// Repeating the request must not look like success.
	_, err = c.Publish(ctx, r)
	want(t, "publish again", err, model.ErrPublishedDifferently)
	want(t, "an administrator", c.MakeAdministrator(ctx, site2, by), nil)
	want(t, "withdraw the other", c.Withdraw(ctx, site2, usage, other, because("x")), nil)
	if ks := takeGarbage(t, c, 9); !slices.Equal(ks, []content.Key{k}) {
		t.Errorf("took %v, want %s", ks, k)
	}
}

func history(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	if ms, err := c.ListMessages(ctx, logs, "", 9); err != nil || len(ms) != 0 {
		t.Errorf("at first: %v, %v", ms, err)
	}
	fp1, _, m1 := publishAt(t, c, logs, now)
	if _, err := c.StageHeld(ctx, stageRequest(site2, fp1, "again"), catalogue.ShortcutServer); err != nil {
		t.Fatal(err)
	}
	r := request(site2, fp1, logs)
	r.Description = "Described"
	m2 := publish(t, c, r)[0].Message
	_, _, elsewhere := publishAt(t, c, usage, now)
	_, _, m3 := publishAt(t, c, logs, now)

	list := func(before string, limit int, w ...string) []catalogue.Message {
		t.Helper()
		ms, err := c.ListMessages(ctx, logs, before, limit)
		var ids []string
		for _, m := range ms {
			ids = append(ids, m.ID)
		}
		if err != nil || !slices.Equal(ids, w) {
			t.Errorf("before %q: %v, %v; want %v", before, ids, err, w)
		}
		return ms
	}
	list("", 9, m3, m2, m1)
	list("", 2, m3, m2)
	list(m2, 2, m1)
	list(m1, 2)
	_, err := c.ListMessages(ctx, logs, elsewhere, 2)
	want(t, "after one in another channel", err, model.ErrNotFound)
	_, err = c.ListMessages(ctx, channel("isp/x"), "", 2)
	want(t, "no such channel", err, model.ErrNotFound)
	_, err = c.GetMessage(ctx, logs, elsewhere)
	want(t, "one in another channel", err, model.ErrNotFound)

	// What became of the first.
	at := func(n int) time.Time { return now.Add(time.Duration(n) * time.Minute) }
	for _, n := range []int{1, 2} {
		_, err := c.Fetch(ctx, loader, logsBilling, m1, at(n))
		want(t, "fetch", err, nil)
	}
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m1, fp1, at(3)), nil)
	claim(t, c, loader, "", m1)
	m, err := c.GetMessage(ctx, logs, m1)
	want(t, "get", err, nil)
	text := ""
	since := func(t time.Time) string {
		if t.IsZero() {
			return "-"
		}
		return t.Sub(now).String()
	}
	for _, d := range m.Deliveries {
		text += fmt.Sprintf("%s %s %s %s %s; ", d.Subscription, d.State, since(d.First), since(d.Last), since(d.Settled))
	}
	if text != "archive pending - - -; billing acknowledged 1m0s 2m0s 3m0s; jobs claimed - - -; " || m.Fingerprint != fp1 || !m.Uploaded || !m.Kept || !m.Published.Equal(now) || m.Name != fp1.String() || m.Publisher == "" {
		t.Errorf("%+v; %s", m, text)
	}
	if m := list("", 9, m3, m2, m1)[1]; m.Uploaded || m.Name != "again" || m.Description != "Described" {
		t.Errorf("the one that was only quoted is %+v", m)
	}
}

func prune(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	setRetention(t, c, catalogue.Retention{MinDays: 1})
	fp1, _, m1 := publishAt(t, c, logs, now)
	_, _, m2 := publishAt(t, c, logs, now.Add(time.Hour))
	_, _, m3 := publishAt(t, c, logs, now.Add(2*day))
	want(t, "collect", c.Acknowledge(ctx, loader, logsBilling, m1, fp1, now), nil)
	want(t, "finish", c.FinishWork(ctx, loader, claim(t, c, loader, "", m1).Item, nil, now), nil)
	pruned := func(before time.Time, limit, n int, left ...string) {
		t.Helper()
		if got, err := c.Prune(ctx, before, limit); got != n || err != nil {
			t.Errorf("Prune = %d, %v; want %d", got, err, n)
		}
		ms, err := c.ListMessages(ctx, logs, "", 9)
		var ids []string
		for _, m := range ms {
			ids = append(ids, m.ID)
		}
		if err != nil || !slices.Equal(ids, left) {
			t.Errorf("%v are left, %v; want %v", ids, err, left)
		}
	}
	pruned(now.Add(400*day), 9, 0, m3, m2, m1) // while there is content, there are records
	if _, ok, err := c.Reclaim(ctx, now.Add(400*day), 200); !ok || err != nil {
		t.Fatal(ok, err)
	}
	pruned(now, 9, 0, m3, m2, m1)
	pruned(now.Add(day), 1, 1, m3, m2)
	pruned(now.Add(day), 9, 1, m3)
	pruned(now.Add(400*day), 9, 0, m3)

	// The totals remain, and so does everything else.
	s := get(t, c, logsBilling)
	if s.Activity.Acknowledgements != 1 || s.Activity.Misses != 1 || s.Backlog.Messages != 1 {
		t.Errorf("afterwards: %+v", s)
	}
	_, err := c.Fetch(ctx, loader, logsBilling, m1, now)
	want(t, "fetch what is forgotten", err, model.ErrNotFound)
	_, err = c.Publish(ctx, request(site1, fp1, logs))
	want(t, "repeat what is forgotten", err, model.ErrPublishedDifferently)
}

func damage(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	if _, _, ok, err := c.LeastChecked(ctx); ok || err != nil {
		t.Errorf("LeastChecked = %v, %v, with nothing there", ok, err)
	}
	fp, k, m := publishAt(t, c, logs, now)
	r := stageRequest(site1, file(), "")
	r.At = now.Add(time.Hour)
	k2 := content.NewKey(r.Fingerprint)
	_, err := c.Stage(ctx, r, k2)
	want(t, "stage", err, nil)
	least := func(w content.Key, at time.Time) {
		t.Helper()
		if got, when, ok, err := c.LeastChecked(ctx); got != w || !when.Equal(at) || !ok || err != nil {
			t.Errorf("LeastChecked = %s, %s, %v, %v; want %s, %s", got, when, ok, err, w, at)
		}
	}
	check := func(k content.Key, at time.Time, sound, news bool) {
		t.Helper()
		if got, err := c.Checked(ctx, k, at, sound); got != news || err != nil {
			t.Errorf("Checked(%s) = %v, %v; want %v", k, got, err, news)
		}
	}
	held := func(a model.AccountRef, fp model.Fingerprint, w bool) {
		t.Helper()
		if got, err := c.IsHeld(ctx, a, fp, catalogue.ShortcutServer); got != w || err != nil {
			t.Errorf("IsHeld = %v, %v; want %v", got, err, w)
		}
		if got, err := c.StageHeld(ctx, stageRequest(a, fp, ""), catalogue.ShortcutServer); got != w || err != nil {
			t.Errorf("StageHeld = %v, %v; want %v", got, err, w)
		}
	}
	damaged := func(n int64) {
		t.Helper()
		if s, err := c.Statistics(ctx, "", now); s.Damaged != n || err != nil {
			t.Errorf("%d are damaged, %v; want %d", s.Damaged, err, n)
		}
	}
	least(k, now)
	check(k, now.Add(2*time.Hour), true, false)
	least(k2, now.Add(time.Hour))
	check(content.NewKey(fp), now, true, false)

	check(k, now.Add(3*time.Hour), false, true)
	check(k2, now.Add(3*time.Hour), false, true)
	check(k2, now.Add(3*time.Hour), false, false) // it was known
	damaged(2)
	held(site2, fp, false)
	held(site1, r.Fingerprint, false) // though it is in this account's own staging area
	_, err = c.Publish(ctx, request(site1, r.Fingerprint, logs))
	want(t, "publish what is damaged", err, model.ErrDamaged)
	_, err = c.Fetch(ctx, loader, logsBilling, m, now)
	want(t, "fetch what is damaged", err, model.ErrDamaged)
	w := claim(t, c, loader, "", m)
	_, err = c.FetchWork(ctx, loader, w.Item, now)
	want(t, "fetch damaged work", err, model.ErrDamaged)
	wantPending(t, c, logsBilling, m) // it is still owed

	// It was a false alarm for one, and the other is sent again, by anyone.
	check(k2, now.Add(4*time.Hour), true, true)
	held(site1, r.Fingerprint, true)
	again := content.NewKey(fp)
	if surplus, err := c.Stage(ctx, stageRequest(site2, fp, ""), again); surplus != k || err != nil {
		t.Errorf("Stage = %q, %v; want the damaged copy, %q", surplus, err, k)
	}
	damaged(0)
	p, err := c.Fetch(ctx, loader, logsBilling, m, now)
	if err != nil || p.Content != again {
		t.Errorf("Fetch = %+v, %v; want %s", p, err, again)
	}
	_, err = c.FetchWork(ctx, loader, w.Item, now)
	want(t, "fetch repaired work", err, nil)
	if surplus, err := c.Stage(ctx, stageRequest(site2, fp, ""), k); surplus != k || err != nil {
		t.Errorf("Stage = %q, %v, though what is held is sound", surplus, err)
	}
}
