// Package cataloguetest checks that an implementation of catalogue.Catalogue
// behaves as the interface promises.
package cataloguetest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/model"
)

var (
	ctx = context.Background()
	now = time.Date(2026, 12, 24, 2, 0, 0, 123_000_000, time.UTC)
	by  = catalogue.Created{At: now, By: "panama"}
	why = catalogue.About{Purpose: "Testing", Team: "Tests"}
)

// Two groups. isp publishes to its own channels and to one of billing's.
var (
	site1    = account("isp/site1")
	site2    = account("isp/site2")
	loader   = account("billing/loader")
	stranger = account("billing/stranger")

	logs  = channel("isp/logs")
	audit = channel("isp/audit")
	usage = channel("billing/usage")
	quiet = channel("isp/quiet") // nobody publishes to it

	logsArchive  = model.SubscriptionRef{ChannelRef: logs, Subscription: "archive"}
	logsBilling  = model.SubscriptionRef{ChannelRef: logs, Subscription: "billing"}
	auditArchive = model.SubscriptionRef{ChannelRef: audit, Subscription: "archive"}
	usageLoad    = model.SubscriptionRef{ChannelRef: usage, Subscription: "load"}
)

func account(s string) model.AccountRef {
	r, err := model.ParseAccountRef(s)
	if err != nil {
		panic(err)
	}
	return r
}

func channel(s string) model.ChannelRef {
	r := account(s)
	return model.ChannelRef{Group: r.Group, Channel: r.Account}
}

func publisher(c model.ChannelRef, name string, accounts ...model.AccountRef) catalogue.Publisher {
	return catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: c, Publisher: name}, About: why, Accounts: accounts, Created: by}
}

func subscribe(s model.SubscriptionRef, accounts ...model.AccountRef) catalogue.Subscription {
	return catalogue.Subscription{SubscriptionRef: s, About: why, Accounts: accounts, Created: by}
}

// populate fills an empty catalogue with the records above.
func populate(t *testing.T, c catalogue.Catalogue) {
	t.Helper()
	var errs []error
	for _, g := range []string{"isp", "billing"} {
		errs = append(errs, c.CreateGroup(ctx, catalogue.Group{Name: g, Created: by}))
	}
	for _, a := range []model.AccountRef{site1, site2, loader, stranger} {
		errs = append(errs, c.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: a, Created: by}))
	}
	for _, ch := range []model.ChannelRef{logs, audit, usage, quiet} {
		errs = append(errs, c.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: ch, About: why, Created: by}))
	}
	errs = append(errs,
		c.CreatePublisher(ctx, publisher(logs, "sites", site1, site2)),
		c.CreatePublisher(ctx, publisher(audit, "routine", site1)),
		c.CreatePublisher(ctx, publisher(audit, "urgent", site1)),
		c.CreatePublisher(ctx, publisher(usage, "isp", site1)),
		c.CreateSubscription(ctx, subscribe(logsArchive, site2)),
		c.CreateSubscription(ctx, subscribe(logsBilling, loader)),
		c.CreateSubscription(ctx, subscribe(auditArchive, site2)),
		c.CreateSubscription(ctx, subscribe(usageLoad, loader)),
	)
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}
}

// Run tests the catalogues that open returns. Each call must give an empty one.
func Run(t *testing.T, open func(t *testing.T) catalogue.Catalogue) {
	for _, c := range []struct {
		name string
		fn   func(*testing.T, catalogue.Catalogue)
	}{
		{"Names", names},
		{"Records", records},
		{"Lists", lists},
		{"Updates", updates},
		{"Roles", roles},
		{"SecretList", secretList},
		{"Certificates", certificates},
		{"CertificateNews", certificateNews},
		{"Disabled", disabled},
		{"Backlog", backlog},
		{"MinimumRetention", minimumRetention},
		{"ReclaimingOrder", reclaimingOrder},
		{"ReclaimingByDeadline", reclaimingByDeadline},
		{"ReclaimingWithoutDeadline", reclaimingWithoutDeadline},
		{"ReclaimingShared", reclaimingShared},
		{"Deadlines", deadlines},
		{"RetentionOfWork", retentionOfWork},
		{"Sessions", sessions},
		{"Naming", naming},
		{"UniqueNames", uniqueNames},
		{"LargestFile", largestFile},
		{"Guarantee", guarantee},
		{"NoMinimum", noMinimum},
		{"ReclaimingMany", reclaimingMany},
		{"EndPublisher", endPublisher},
		{"EndSubscription", endSubscription},
		{"Stages", stages},
		{"Withdraw", withdraw},
		{"History", history},
		{"Prune", prune},
		{"Damage", damage},
		{"Clock", clock},
		{"Events", events},
		{"EventPages", eventPages},
		{"Announce", announce},
		{"Administrators", administrators},
		{"Managers", managers},
		{"Activity", activity},
		{"Notes", notes},
		{"AutomaticNotes", automaticNotes},
		{"SilenceAndReviews", silenceAndReviews},
		{"Seen", seen},
		{"AccountSubscriptions", accountSubscriptions},
		{"Statistics", statistics},
		{"Queue", queue},
		{"Requeue", requeue},
		{"QueueOrNot", queueOrNot},
		{"ConcurrentClaims", concurrentClaims},
		{"Refusals", refusals},
		{"Secrets", secrets},
		{"IsPublisher", isPublisher},
		{"PublishAndCollect", publishAndCollect},
		{"Fetch", fetch},
		{"NoBacklog", noBacklog},
		{"WithBacklog", withBacklog},
		{"Courtesy", courtesy},
		{"AllOrNothing", allOrNothing},
		{"PublisherRoles", publisherRoles},
		{"PublishNames", publishNames},
		{"RepeatedPublish", repeatedPublish},
		{"PublishAgain", publishAgain},
		{"PublishUnknown", publishUnknown},
		{"AcknowledgeRefusals", acknowledgeRefusals},
		{"Staging", staging},
		{"SharedContent", sharedContent},
		{"Shortcuts", shortcuts},
		{"Expiry", expiry},
		{"Garbage", garbage},
		{"Forgotten", forgotten},
		{"ConcurrentPublish", concurrentPublish},
		{"ConcurrentStaging", concurrentStaging},
	} {
		t.Run(c.name, func(t *testing.T) {
			cat := open(t)
			populate(t, cat)
			c.fn(t, cat)
		})
	}
}

func want(t *testing.T, what string, got, want error) {
	t.Helper()
	if !errors.Is(got, want) {
		t.Errorf("%s: got error %v, want %v", what, got, want)
	}
}

func file() model.Fingerprint { return contenttest.Fingerprint(contenttest.Data(100)) }

func stageRequest(a model.AccountRef, fp model.Fingerprint, name string) catalogue.StageRequest {
	return catalogue.StageRequest{Account: a, Fingerprint: fp, Name: name, At: now, Expires: now.Add(time.Hour)}
}

func stage(t *testing.T, c catalogue.Catalogue, a model.AccountRef, fp model.Fingerprint, name string) content.Key {
	t.Helper()
	k := content.NewKey(fp)
	surplus, err := c.Stage(ctx, stageRequest(a, fp, name), k)
	if err != nil {
		t.Fatal(err)
	}
	if surplus != "" && surplus != k {
		t.Fatalf("surplus is %q, which is not the key given", surplus)
	}
	return k
}

func request(a model.AccountRef, fp model.Fingerprint, channels ...model.ChannelRef) catalogue.PublishRequest {
	r := catalogue.PublishRequest{Account: a, Fingerprint: fp, At: now, RememberUntil: now.Add(time.Hour)}
	for _, ch := range channels {
		r.Targets = append(r.Targets, catalogue.Target{Channel: ch})
	}
	return r
}

func publish(t *testing.T, c catalogue.Catalogue, r catalogue.PublishRequest) []catalogue.Published {
	t.Helper()
	p, err := c.Publish(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	out := p.Messages
	if len(out) != len(r.Targets) {
		t.Fatalf("published to %d channels, want %d", len(out), len(r.Targets))
	}
	for i := range out {
		if out[i].Channel != r.Targets[i].Channel || out[i].Message == "" {
			t.Fatalf("result %d is %+v, for target %+v", i, out[i], r.Targets[i])
		}
	}
	return out
}

// collector is the account allowed to collect from each subscription.
var collector = map[model.SubscriptionRef]model.AccountRef{logsArchive: site2, logsBilling: loader, auditArchive: site2, usageLoad: loader, jobs: loader}

func pending(t *testing.T, c catalogue.Catalogue, s model.SubscriptionRef) []catalogue.Pending {
	t.Helper()
	ps, err := c.Pending(ctx, collector[s], s, "", 1_000_000)
	if err != nil {
		t.Fatal(err)
	}
	return ps
}

func wantPending(t *testing.T, c catalogue.Catalogue, s model.SubscriptionRef, messages ...string) {
	t.Helper()
	var got []string
	for _, p := range pending(t, c, s) {
		got = append(got, p.Message)
	}
	if !slices.Equal(got, messages) {
		t.Errorf("%s is owed %v, want %v", s, got, messages)
	}
}

func names(t *testing.T, c catalogue.Catalogue) {
	want(t, "group", c.CreateGroup(ctx, catalogue.Group{Name: "isp"}), model.ErrExists)
	want(t, "account", c.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: site1}), model.ErrExists)
	want(t, "channel", c.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: logs, About: why}), model.ErrExists)
	want(t, "publisher", c.CreatePublisher(ctx, publisher(logs, "sites", site1)), model.ErrExists)
	want(t, "subscription", c.CreateSubscription(ctx, subscribe(logsArchive, site1)), model.ErrExists)
	// The same names are free elsewhere, and case matters.
	want(t, "account in another group", c.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: account("billing/site1")}), nil)
	want(t, "channel in another group", c.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: channel("billing/logs"), About: why}), nil)
	want(t, "publisher on another channel", c.CreatePublisher(ctx, publisher(usage, "sites", site1)), nil)
	want(t, "different case", c.CreateGroup(ctx, catalogue.Group{Name: "ISP"}), nil)
}

func refusals(t *testing.T, c catalogue.Catalogue) {
	nobody, nowhere := account("isp/nobody"), channel("isp/nowhere")
	want(t, "account in no group", c.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: account("x/y")}), model.ErrNotFound)
	want(t, "channel in no group", c.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: channel("x/y"), About: why}), model.ErrNotFound)
	want(t, "publisher on no channel", c.CreatePublisher(ctx, publisher(nowhere, "p", site1)), model.ErrNotFound)
	want(t, "publisher for nobody", c.CreatePublisher(ctx, publisher(logs, "p", site1, nobody)), model.ErrNotFound)
	want(t, "the same again, properly", c.CreatePublisher(ctx, publisher(logs, "p", site1)), nil) // so nothing was left behind
	want(t, "subscription for nobody", c.CreateSubscription(ctx, subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "s"}, nobody)), model.ErrNotFound)

	want(t, "bad group name", c.CreateGroup(ctx, catalogue.Group{Name: "-"}), model.ErrInvalid)
	want(t, "no accounts", c.CreatePublisher(ctx, publisher(logs, "q")), model.ErrInvalid)
	want(t, "account twice", c.CreatePublisher(ctx, publisher(logs, "q", site1, site1)), model.ErrInvalid)
	for _, a := range []catalogue.About{{Team: "x"}, {Purpose: "x"}, {Purpose: " \n", Team: "x"}} {
		want(t, fmt.Sprintf("channel with %+v", a), c.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: nowhere, About: a}), model.ErrInvalid)
		p := publisher(logs, "q", site1)
		p.About = a
		want(t, fmt.Sprintf("publisher with %+v", a), c.CreatePublisher(ctx, p), model.ErrInvalid)
		s := subscribe(model.SubscriptionRef{ChannelRef: logs, Subscription: "q"}, site1)
		s.About = a
		want(t, fmt.Sprintf("subscription with %+v", a), c.CreateSubscription(ctx, s), model.ErrInvalid)
	}
}

func publishAndCollect(t *testing.T, c catalogue.Catalogue) {
	f1, f2 := file(), file()
	k1 := stage(t, c, site1, f1, "one.log")
	stage(t, c, site2, f2, "two.log")
	r := request(site1, f1, logs)
	r.Description = "The first – with \"odd\"\nformatting"
	m1 := publish(t, c, r)[0]
	r2 := request(site2, f2, logs)
	r2.At = now.Add(-time.Hour) // a clock set back must not change the order
	m2 := publish(t, c, r2)[0]
	if m1.Name != "one.log" || m1.Message == m2.Message {
		t.Errorf("published %+v and %+v", m1, m2)
	}

	ps := pending(t, c, logsArchive)
	if len(ps) != 2 {
		t.Fatalf("%d pending, want 2", len(ps))
	}
	if !ps[0].Published.Equal(now) {
		t.Errorf("published at %v, want %v", ps[0].Published, now)
	}
	ps[0].Published = time.Time{}
	if w := (catalogue.Pending{Message: m1.Message, Fingerprint: f1, Name: "one.log", Description: r.Description, Publisher: "sites", Content: k1}); ps[0] != w {
		t.Errorf("pending is\n%+v, want\n%+v", ps[0], w)
	}
	wantPending(t, c, logsArchive, m1.Message, m2.Message)
	wantPending(t, c, auditArchive)
	if one, err := c.Pending(ctx, site2, logsArchive, "", 1); err != nil || len(one) != 1 || one[0].Message != m1.Message {
		t.Errorf("with a limit of 1: %v, %v", one, err)
	}

	// Acknowledging affects one subscription only, and can be repeated.
	for range 2 {
		want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m1.Message, f1, now), nil)
	}
	wantPending(t, c, logsArchive, m2.Message)
	wantPending(t, c, logsBilling, m1.Message, m2.Message)
}

func noBacklog(t *testing.T, c catalogue.Catalogue) {
	f1, f2 := file(), file()
	stage(t, c, site1, f1, "")
	stage(t, c, site1, f2, "")
	publish(t, c, request(site1, f1, logs))
	late := model.SubscriptionRef{ChannelRef: logs, Subscription: "late"}
	want(t, "subscribe", c.CreateSubscription(ctx, subscribe(late, site1)), nil)
	m := publish(t, c, request(site1, f2, logs))[0]
	ps, err := c.Pending(ctx, site1, late, "", 10)
	if err != nil || len(ps) != 1 || ps[0].Message != m.Message {
		t.Errorf("a new subscription is owed %v, %v; want only what came after it", ps, err)
	}
}

func allOrNothing(t *testing.T, c catalogue.Catalogue) {
	f := file()
	stage(t, c, site1, f, "")
	for _, bad := range []struct {
		ch  model.ChannelRef
		err error
	}{{quiet, model.ErrNotPublisher}, {channel("isp/nowhere"), model.ErrNotFound}, {audit, model.ErrAmbiguousPublisher}} {
		out, err := c.Publish(ctx, request(site1, f, logs, usage, bad.ch))
		want(t, bad.ch.String(), err, bad.err)
		if out.Messages != nil {
			t.Errorf("results %v despite an error", out)
		}
	}
	wantPending(t, c, logsArchive)
	wantPending(t, c, usageLoad)
	// It is still staged, so the request can be corrected.
	ms := publish(t, c, request(site1, f, usage, logs))
	wantPending(t, c, usageLoad, ms[0].Message)
	wantPending(t, c, logsArchive, ms[1].Message)
}

func publisherRoles(t *testing.T, c catalogue.Catalogue) {
	f := file()
	for _, a := range []model.AccountRef{site1, site2} {
		stage(t, c, a, f, "")
	}
	_, err := c.Publish(ctx, request(site2, f, audit))
	want(t, "no role", err, model.ErrNotPublisher)
	r := request(site1, f, audit)
	r.Targets[0].Publisher = "sites" // exists, but on another channel
	_, err = c.Publish(ctx, r)
	want(t, "publisher from another channel", err, model.ErrNotPublisher)
	r.Targets[0].Publisher = "urgent"
	publish(t, c, r)
	if ps := pending(t, c, auditArchive); len(ps) != 1 || ps[0].Publisher != "urgent" {
		t.Errorf("pending %+v, want one from urgent", ps)
	}
}

func publishNames(t *testing.T, c catalogue.Catalogue) {
	f1, f2, f3 := file(), file(), file()
	stage(t, c, site1, f1, "staged")
	stage(t, c, site1, f2, "staged")
	stage(t, c, site1, f3, "")
	r := request(site1, f1, logs)
	r.Name = "chosen"
	if n := publish(t, c, r)[0].Name; n != "chosen" {
		t.Errorf("name is %q, want the one in the request", n)
	}
	if n := publish(t, c, request(site1, f2, logs))[0].Name; n != "staged" {
		t.Errorf("name is %q, want the one it was staged under", n)
	}
	if n := publish(t, c, request(site1, f3, logs))[0].Name; n != f3.String() {
		t.Errorf("name is %q, want the fingerprint", n)
	}
}

func repeatedPublish(t *testing.T, c catalogue.Catalogue) {
	f := file()
	stage(t, c, site1, f, "x")
	r := request(site1, f, logs, usage)
	r.Description = "d"
	first := publish(t, c, r)

	r.At = now.Add(time.Minute)
	if p, err := c.Publish(ctx, r); err != nil || !p.Repeated {
		t.Errorf("Repeated = %v, %v; want true", p.Repeated, err)
	}
	if again := publish(t, c, r); !slices.Equal(again, first) {
		t.Errorf("repeating gave %v, want %v", again, first)
	}
	r.Targets[0], r.Targets[1] = r.Targets[1], r.Targets[0]
	if again := publish(t, c, r); again[0] != first[1] || again[1] != first[0] {
		t.Errorf("repeating in another order gave %v, want %v reversed", again, first)
	}
	r.Name = "x" // now said outright, but the same as before
	publish(t, c, r)

	differ := func(what string, fn func(*catalogue.PublishRequest)) {
		q := r
		q.Targets = slices.Clone(r.Targets)
		fn(&q)
		_, err := c.Publish(ctx, q)
		want(t, what, err, model.ErrPublishedDifferently)
	}
	differ("fewer channels", func(q *catalogue.PublishRequest) { q.Targets = q.Targets[:1] })
	differ("more channels", func(q *catalogue.PublishRequest) {
		q.Targets = append(q.Targets, catalogue.Target{Channel: audit, Publisher: "urgent"})
	})
	differ("another channel", func(q *catalogue.PublishRequest) {
		q.Targets[0] = catalogue.Target{Channel: audit, Publisher: "urgent"}
	})
	differ("another publisher", func(q *catalogue.PublishRequest) { q.Targets[0].Publisher = "other" })
	differ("another name", func(q *catalogue.PublishRequest) { q.Name = "y" })
	differ("another description", func(q *catalogue.PublishRequest) { q.Description = "" })
	wantPending(t, c, logsArchive, first[0].Message)
	wantPending(t, c, usageLoad, first[1].Message)
}

// Two identical reports on successive nights are two messages.
func publishAgain(t *testing.T, c catalogue.Catalogue) {
	f := file()
	stage(t, c, site1, f, "report")
	m1 := publish(t, c, request(site1, f, logs))[0]
	if held, err := c.StageHeld(ctx, stageRequest(site1, f, "report"), catalogue.ShortcutGroup); !held || err != nil {
		t.Fatalf("StageHeld = %v, %v", held, err)
	}
	m2 := publish(t, c, request(site1, f, logs))[0]
	stage(t, c, site1, f, "report") // or by uploading it all over again
	m3 := publish(t, c, request(site1, f, logs))[0]
	wantPending(t, c, logsArchive, m1.Message, m2.Message, m3.Message)
}

func publishUnknown(t *testing.T, c catalogue.Catalogue) {
	f := file()
	_, err := c.Publish(ctx, request(site1, f, logs))
	want(t, "never staged", err, model.ErrNotFound)
	stage(t, c, site2, f, "")
	_, err = c.Publish(ctx, request(site1, f, logs))
	want(t, "staged by someone else", err, model.ErrNotFound)
	_, err = c.Publish(ctx, request(account("isp/nobody"), f, logs))
	want(t, "unknown account", err, model.ErrNotFound)
	_, err = c.Publish(ctx, request(site2, f))
	want(t, "no channels", err, model.ErrInvalid)
	_, err = c.Publish(ctx, request(site2, f, logs, logs))
	want(t, "the same channel twice", err, model.ErrInvalid)
	r := request(site2, f, logs)
	r.Name = "../x"
	_, err = c.Publish(ctx, r)
	want(t, "bad name", err, model.ErrInvalid)
	r = request(site2, f, logs)
	r.Description = strings.Repeat("x", catalogue.MaxDescription+1)
	_, err = c.Publish(ctx, r)
	want(t, "long description", err, model.ErrInvalid)
	wantPending(t, c, logsArchive)
}

func acknowledgeRefusals(t *testing.T, c catalogue.Catalogue) {
	f := file()
	stage(t, c, site1, f, "")
	ms := publish(t, c, request(site1, f, logs, usage))
	want(t, "wrong fingerprint", c.Acknowledge(ctx, site2, logsArchive, ms[0].Message, file(), now), model.ErrMismatch)
	want(t, "no such message", c.Acknowledge(ctx, site2, logsArchive, "x", f, now), model.ErrNotFound)
	want(t, "message from another channel", c.Acknowledge(ctx, site2, logsArchive, ms[1].Message, f, now), model.ErrNotFound)
	want(t, "someone else's subscription", c.Acknowledge(ctx, loader, logsArchive, ms[0].Message, f, now), model.ErrNotSubscriber)
	want(t, "no such subscription", c.Acknowledge(ctx, site2, model.SubscriptionRef{ChannelRef: logs, Subscription: "x"}, ms[0].Message, f, now), model.ErrNotFound)
	_, err := c.Pending(ctx, loader, logsArchive, "", 10)
	want(t, "listing someone else's subscription", err, model.ErrNotSubscriber)
	_, err = c.Pending(ctx, site1, logsArchive, "", 10)
	want(t, "listing as a publisher only", err, model.ErrNotSubscriber)
	wantPending(t, c, logsArchive, ms[0].Message)
}

func staging(t *testing.T, c catalogue.Catalogue) {
	f1, f2 := file(), file()
	stage(t, c, site1, f1, "one")
	stage(t, c, site1, f2, "")
	r := stageRequest(site1, f1, "renamed")
	r.At, r.Expires = now.Add(time.Minute), now.Add(2*time.Hour)
	if _, err := c.Stage(ctx, r, content.NewKey(f1)); err != nil {
		t.Fatal(err)
	}
	publish(t, c, request(site1, f2, logs))
	got, err := c.Staged(ctx, site1)
	if err != nil || len(got) != 2 {
		t.Fatalf("Staged = %v, %v; want 2", got, err)
	}
	if g := got[0]; g.Fingerprint != f1 || g.Name != "renamed" || !g.Updated.Equal(r.At) || !g.Expires.Equal(r.Expires) || g.Published {
		t.Errorf("first is %+v", g)
	}
	if g := got[1]; g.Fingerprint != f2 || !g.Published {
		t.Errorf("second is %+v", g)
	}
	if got, err := c.Staged(ctx, site2); err != nil || len(got) != 0 {
		t.Errorf("another account sees %v, %v", got, err)
	}
	want(t, "someone else's file", c.Unstage(ctx, site2, f1), model.ErrNotFound)
	want(t, "a published file", c.Unstage(ctx, site1, f2), model.ErrNotFound)
	want(t, "unstage", c.Unstage(ctx, site1, f1), nil)
	want(t, "unstage again", c.Unstage(ctx, site1, f1), model.ErrNotFound)

	_, err = c.Stage(ctx, stageRequest(site1, f1, "a/b"), content.NewKey(f1))
	want(t, "bad name", err, model.ErrInvalid)
	_, err = c.Stage(ctx, stageRequest(site1, f1, ""), content.NewKey(f2))
	want(t, "key for another file", err, model.ErrInvalid)
	_, err = c.Stage(ctx, stageRequest(account("isp/nobody"), f1, ""), content.NewKey(f1))
	want(t, "unknown account", err, model.ErrNotFound)
}

func sharedContent(t *testing.T, c catalogue.Catalogue) {
	f := file()
	k1, k2 := content.NewKey(f), content.NewKey(f)
	if s, err := c.Stage(ctx, stageRequest(site1, f, ""), k1); s != "" || err != nil {
		t.Fatalf("first copy: surplus %q, %v", s, err)
	}
	if s, err := c.Stage(ctx, stageRequest(loader, f, ""), k2); s != k2 || err != nil {
		t.Fatalf("second copy: surplus %q, %v; want %q", s, err, k2)
	}
	publish(t, c, request(site1, f, logs))
	if ps := pending(t, c, logsArchive); ps[0].Content != k1 {
		t.Errorf("content is %q, want the copy that was kept, %q", ps[0].Content, k1)
	}
}

func shortcuts(t *testing.T, c catalogue.Catalogue) {
	// What each kind of account is told, for a file that site1 uploaded and
	// published to usage, which belongs to billing.
	try := func(what string, a model.AccountRef, fp model.Fingerprint, s catalogue.Shortcut, want bool) {
		t.Helper()
		before, _ := c.Staged(ctx, a)
		if held, err := c.IsHeld(ctx, a, fp, s); err != nil || held != want {
			t.Errorf("%s: IsHeld = %v, %v; want %v", what, held, err, want)
		}
		if after, _ := c.Staged(ctx, a); !slices.Equal(after, before) {
			t.Errorf("%s: IsHeld changed something", what)
		}
		held, err := c.StageHeld(ctx, stageRequest(a, fp, ""), s)
		if err != nil || held != want {
			t.Errorf("%s: StageHeld = %v, %v; want %v", what, held, err, want)
		}
		after, _ := c.Staged(ctx, a)
		if !held && len(after) != len(before) {
			t.Errorf("%s: refused, yet staged", what)
		}
		if held {
			c.Unstage(ctx, a, fp)
		}
	}
	const group, server, off = catalogue.ShortcutGroup, catalogue.ShortcutServer, catalogue.ShortcutOff

	f := file()
	try("nobody has it", site1, f, server, false)
	stage(t, c, site1, f, "")
	try("staged by a colleague", site2, f, group, true)
	try("staged in another group", loader, f, group, false)
	try("staged in another group, server-wide", loader, f, server, true)
	try("staged by a colleague, turned off", site2, f, off, false)

	publish(t, c, request(site1, f, usage))
	try("published to the group's channel", stranger, f, group, true)
	try("own upload, published", site1, f, off, false)
	try("own upload, published", site1, f, group, true)

	// Repeating an unfinished job works whatever the setting.
	g := file()
	stage(t, c, site1, g, "")
	try("own upload, not yet published", site1, g, off, true)

	// Another group's file stays hidden once it is published there.
	h := file()
	stage(t, c, site1, h, "")
	publish(t, c, request(site1, h, logs))
	try("published in another group", loader, h, group, false)

	// An account's own upload counts wherever it was published, even after
	// its staging record has gone.
	u := file()
	stage(t, c, site1, u, "")
	publish(t, c, request(site1, u, usage))
	if _, err := c.ExpireStaging(ctx, now.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	try("own upload, long ago, to another group", site1, u, group, true)
	try("a colleague's upload, to another group", site2, u, group, false)
}

func expiry(t *testing.T, c catalogue.Catalogue) {
	f1, f2 := file(), file()
	stage(t, c, site1, f1, "")
	stage(t, c, site1, f2, "")
	r := request(site1, f2, logs)
	r.RememberUntil = now.Add(3 * time.Hour)
	m := publish(t, c, r)[0]
	for _, x := range []struct {
		after time.Duration
		n     int
		left  int
	}{{time.Hour - time.Millisecond, 0, 2}, {time.Hour, 1, 1}, {3*time.Hour - time.Millisecond, 0, 1}, {3 * time.Hour, 0, 0}} {
		if n, err := c.ExpireStaging(ctx, now.Add(x.after)); n[site1] != x.n || len(n) != min(x.n, 1) || err != nil {
			t.Errorf("after %v: ExpireStaging = %v, %v; want %d", x.after, n, err, x.n)
		}
		if got, err := c.Staged(ctx, site1); err != nil || len(got) != x.left {
			t.Errorf("after %v: %d left, %v; want %d", x.after, len(got), err, x.left)
		}
	}
	wantPending(t, c, logsArchive, m.Message) // publication is not undone
}

func takeGarbage(t *testing.T, c catalogue.Catalogue, limit int) []content.Key {
	t.Helper()
	ks, err := c.TakeGarbage(ctx, limit)
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

func garbage(t *testing.T, c catalogue.Catalogue) {
	f, g := file(), file()
	kf := stage(t, c, site1, f, "")
	stage(t, c, site2, f, "")
	stage(t, c, site1, g, "")
	publish(t, c, request(site1, g, logs))
	if ks := takeGarbage(t, c, 10); len(ks) != 0 {
		t.Fatalf("took %v, all of it needed", ks)
	}
	want(t, "unstage", c.Unstage(ctx, site1, f), nil)
	if ks := takeGarbage(t, c, 10); len(ks) != 0 {
		t.Fatalf("took %v, which another account still has staged", ks)
	}
	want(t, "unstage", c.Unstage(ctx, site2, f), nil)
	if ks := takeGarbage(t, c, 10); !slices.Equal(ks, []content.Key{kf}) {
		t.Fatalf("took %v, want %v", ks, kf)
	}
	if held, err := c.StageHeld(ctx, stageRequest(site1, f, ""), catalogue.ShortcutServer); held || err != nil {
		t.Errorf("StageHeld = %v, %v, though the file is gone", held, err)
	}
	// A new copy is a new start.
	k2 := content.NewKey(f)
	if s, err := c.Stage(ctx, stageRequest(site1, f, ""), k2); s != "" || err != nil {
		t.Errorf("surplus %q, %v", s, err)
	}

	for range 5 {
		x := file()
		stage(t, c, site1, x, "")
		want(t, "unstage", c.Unstage(ctx, site1, x), nil)
	}
	if a, b, e := len(takeGarbage(t, c, 3)), len(takeGarbage(t, c, 3)), len(takeGarbage(t, c, 3)); a != 3 || b != 2 || e != 0 {
		t.Errorf("with a limit of 3, took %d, %d, %d; want 3, 2, 0", a, b, e)
	}
}

func forgotten(t *testing.T, c catalogue.Catalogue) {
	f := file()
	kept := stage(t, c, site1, f, "")
	lost := content.NewKey(f)
	got, err := c.Forgotten(ctx, []content.Key{kept, lost})
	if err != nil || !slices.Equal(got, []content.Key{lost}) {
		t.Errorf("Forgotten = %v, %v; want %v", got, err, lost)
	}
	if got, err := c.Forgotten(ctx, nil); err != nil || len(got) != 0 {
		t.Errorf("Forgotten(nil) = %v, %v", got, err)
	}
}

// Many impatient copies of one request must still publish it only once.
func concurrentPublish(t *testing.T, c catalogue.Catalogue) {
	f := file()
	stage(t, c, site1, f, "")
	results := make([][]catalogue.Published, 20)
	var originals atomic.Int32
	var wg sync.WaitGroup
	for i := range results {
		wg.Go(func() {
			p, err := c.Publish(ctx, request(site1, f, logs, usage))
			if err != nil {
				t.Error(err)
			}
			if results[i] = p.Messages; !p.Repeated {
				originals.Add(1)
			}
		})
	}
	wg.Wait()
	for _, r := range results[1:] {
		if !slices.Equal(r, results[0]) {
			t.Fatalf("results differ: %v and %v", r, results[0])
		}
	}
	if n := originals.Load(); n != 1 {
		t.Errorf("%d requests claim to be the original", n)
	}
	wantPending(t, c, logsArchive, results[0][0].Message)
}

// Uploads, discards and garbage collection all fight over the same few files.
// Whatever happens, a file that is published must be one that was not taken
// away, and every copy must be accounted for.
func concurrentStaging(t *testing.T, c catalogue.Catalogue) {
	files := []model.Fingerprint{file(), file(), file()}
	var mu sync.Mutex
	exists := map[content.Key]bool{}
	remove := func(ks ...content.Key) {
		mu.Lock()
		defer mu.Unlock()
		for _, k := range ks {
			if !exists[k] {
				t.Errorf("%s was given up twice", k)
			}
			delete(exists, k)
		}
	}
	var wg sync.WaitGroup
	for _, a := range []model.AccountRef{site1, site2} {
		for i := range 4 {
			wg.Go(func() {
				for n := range 50 {
					f := files[(i+n)%len(files)]
					k := content.NewKey(f)
					mu.Lock()
					exists[k] = true
					mu.Unlock()
					surplus, err := c.Stage(ctx, stageRequest(a, f, ""), k)
					if err != nil {
						t.Error(err)
						return
					}
					if surplus != "" {
						remove(surplus)
					}
					if n%10 == 0 {
						_, err = c.Publish(ctx, request(a, f, logs))
					} else {
						err = c.Unstage(ctx, a, f)
					}
					if err != nil && !errors.Is(err, model.ErrNotFound) { // others share the account
						t.Error(err)
					}
					ks, err := c.TakeGarbage(ctx, 10)
					if err != nil {
						t.Error(err)
					}
					remove(ks...)
				}
			})
		}
	}
	wg.Wait()
	ps := pending(t, c, logsArchive)
	if len(ps) == 0 {
		t.Error("nothing was published")
	}
	for _, p := range ps {
		if !exists[p.Content] {
			t.Errorf("message %s has lost its content", p.Message)
		}
	}
	var all []content.Key
	for k := range exists {
		all = append(all, k)
	}
	if lost, err := c.Forgotten(ctx, all); err != nil || len(lost) != 0 {
		t.Errorf("copies unaccounted for: %v, %v", lost, err)
	}
}

func secrets(t *testing.T, c catalogue.Catalogue) {
	h1, h2, wrong := [32]byte{1}, [32]byte{2}, [32]byte{3}
	for i, h := range [][32]byte{h1, h2} { // two at once, so one can replace the other
		want(t, "create", c.CreateCredential(ctx, catalogue.Credential{Account: site1, ID: fmt.Sprint(i), Hash: h, Created: by}), nil)
		want(t, "its own secret", authenticate(c, site1, h), nil)
	}
	want(t, "the first still works", authenticate(c, site1, h1), nil)
	want(t, "wrong secret", authenticate(c, site1, wrong), model.ErrBadSecret)
	want(t, "someone else's secret", authenticate(c, site2, h1), model.ErrBadSecret)
	want(t, "no such account", authenticate(c, account("isp/nobody"), h1), model.ErrBadSecret)
	want(t, "same name in another group", authenticate(c, account("billing/site1"), h1), model.ErrBadSecret)
	want(t, "for no such account", c.CreateCredential(ctx, catalogue.Credential{Account: account("isp/nobody"), ID: "x", Created: by}), model.ErrNotFound)
}

func isPublisher(t *testing.T, c catalogue.Catalogue) {
	for a, w := range map[model.AccountRef]bool{site1: true, site2: true, loader: false, stranger: false} {
		if ok, err := c.IsPublisher(ctx, a); err != nil || ok != w {
			t.Errorf("%s: %v, %v; want %v", a, ok, err, w)
		}
	}
	_, err := c.IsPublisher(ctx, account("isp/nobody"))
	want(t, "no such account", err, model.ErrNotFound)
}

func fetch(t *testing.T, c catalogue.Catalogue) {
	f := file()
	k := stage(t, c, site1, f, "x")
	ms := publish(t, c, request(site1, f, logs, usage))
	if ps := pending(t, c, logsArchive); !ps[0].Fetched.IsZero() {
		t.Errorf("fetched at %v before it was", ps[0].Fetched)
	}
	for _, at := range []time.Time{now.Add(time.Minute), now.Add(time.Hour)} {
		p, err := c.Fetch(ctx, site2, logsArchive, ms[0].Message, at)
		if err != nil || p.Content != k || p.Fingerprint != f || p.Name != "x" || !p.Fetched.Equal(at) {
			t.Errorf("Fetch = %+v, %v", p, err)
		}
	}
	if ps := pending(t, c, logsArchive); len(ps) != 1 || !ps[0].Fetched.Equal(now.Add(time.Hour)) {
		t.Errorf("after fetching, pending is %+v", ps)
	}
	if ps := pending(t, c, logsBilling); !ps[0].Fetched.IsZero() {
		t.Error("another subscription is shown as having fetched it")
	}
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, ms[0].Message, f, now), nil)
	_, err := c.Fetch(ctx, site2, logsArchive, ms[0].Message, now)
	want(t, "fetch again after acknowledging", err, nil)
	wantPending(t, c, logsArchive)

	_, err = c.Fetch(ctx, loader, logsArchive, ms[0].Message, now)
	want(t, "someone else's subscription", err, model.ErrNotSubscriber)
	_, err = c.Fetch(ctx, site2, logsArchive, ms[1].Message, now)
	want(t, "message from another channel", err, model.ErrNotFound)
}
