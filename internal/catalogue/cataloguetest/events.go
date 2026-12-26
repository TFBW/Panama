package cataloguetest

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func lastEvents(t *testing.T, c catalogue.Catalogue, q catalogue.EventQuery) []catalogue.Event {
	t.Helper()
	if q.Limit == 0 {
		q.Limit = 1000
	}
	es, err := c.Events(ctx, q)
	want(t, "events", err, nil)
	return es
}

// events checks that everything that changes something says so.
func events(t *testing.T, c catalogue.Catalogue) {
	boss := catalogue.Created{At: now.Add(time.Hour), By: "it/boss"}
	after := ""
	saw := func(what string, w ...string) {
		t.Helper()
		var got []string
		for _, e := range lastEvents(t, c, catalogue.EventQuery{After: after}) {
			after = e.ID
			audited := ""
			if e.Audited {
				audited = "audited"
			}
			got = append(got, strings.TrimSpace(fmt.Sprintf("%s [%s] %s by %s %s %s", e.Type, e.Group, e.Subject, e.Actor, e.Data.Text(), audited)))
		}
		if !slices.Equal(got, w) {
			t.Errorf("%s:\n%s\nwant\n%s", what, strings.Join(got, "\n"), strings.Join(w, "\n"))
		}
	}
	after = lastEvents(t, c, catalogue.EventQuery{After: catalogue.Latest})[0].ID
	saw("nothing yet")

	g := catalogue.Group{Name: "g", Created: boss}
	want(t, "group", c.CreateGroup(ctx, g), nil)
	want(t, "group", c.CreateGroup(ctx, g), model.ErrExists)
	g.Title, g.Version = "T", 1
	want(t, "group", c.UpdateGroup(ctx, g, boss), nil)
	want(t, "group", c.UpdateGroup(ctx, g, boss), model.ErrStale)
	g.Version = 2
	want(t, "group", c.UpdateGroup(ctx, g, boss), nil)
	saw("groups", `group.created [g] g by it/boss {} audited`, `group.changed [g] g by it/boss {"changes":["title was empty"]} audited`)

	a := catalogue.Account{AccountRef: account("g/a"), Kind: catalogue.System, BelievedFrom: []string{"10.1.2.3", "::1"}, Created: boss}
	want(t, "account", c.CreateAccount(ctx, a), nil)
	if a, err := c.GetAccount(ctx, a.AccountRef); err != nil || !slices.Equal(a.BelievedFrom, []string{"10.1.2.3", "::1"}) {
		t.Errorf("created as %+v, %v", a, err)
	}
	a.Version, a.Disabled, a.StagingQuota, a.BelievedFrom = 1, true, &quota, []string{}
	want(t, "account", c.UpdateAccount(ctx, a, boss), nil)
	if a, err := c.GetAccount(ctx, a.AccountRef); err != nil || a.BelievedFrom != nil {
		t.Errorf("emptied, it is %#v, %v", a.BelievedFrom, err)
	}
	want(t, "credential", c.CreateCredential(ctx, catalogue.Credential{Account: a.AccountRef, ID: "k", Title: "Mine", Created: boss}), nil)
	want(t, "credential", c.RevokeCredential(ctx, a.AccountRef, "k", boss), nil)
	want(t, "credential", c.RevokeCredential(ctx, a.AccountRef, "k", boss), model.ErrNotFound)
	saw("accounts", `account.created [g] g/a by it/boss {"kind":"system"} audited`,
		`account.changed [g] g/a by it/boss {"changes":["staging quota was empty","believed from was \"10.1.2.3, ::1\"","disabled was \"false\""]} audited`,
		`credential.created [g] g/a by it/boss {"credential":"k","title":"Mine","type":"secret"} audited`,
		`credential.revoked [g] g/a by it/boss {"credential":"k","title":"Mine","type":"secret"} audited`)

	ch := channel("g/c")
	want(t, "channel", c.CreateChannel(ctx, catalogue.Channel{ChannelRef: ch, About: why, Retention: catalogue.Retention{MinDays: 1}, Created: boss}), nil)
	p := catalogue.Publisher{PublisherRef: publisherOf(ch, "p"), About: why, Accounts: []model.AccountRef{site1}, Created: boss}
	want(t, "publisher", c.CreatePublisher(ctx, p), nil)
	s := subscribe(model.SubscriptionRef{ChannelRef: ch, Subscription: "s"}, loader)
	s.Queue, s.Created = true, boss
	want(t, "subscription", c.CreateSubscription(ctx, s), nil)
	setStage(t, c, ch, catalogue.Deprecated)
	p.Version, p.Team = 1, "New"
	want(t, "publisher", c.UpdatePublisher(ctx, p, boss), nil)
	s.Version, s.Depends = 1, "X"
	want(t, "subscription", c.UpdateSubscription(ctx, s, boss), nil)
	saw("a channel", `channel.created [g] g/c by it/boss {} audited`,
		`publisher.created [g] g/c:p by it/boss {"accounts":["`+site1.String()+`"]} audited`,
		`subscription.created [g] g/c/s by it/boss {"accounts":["`+loader.String()+`"]} audited`,
		`channel.changed [g] g/c by `+by.By+` {"changes":["stage was \"active\""]} audited`,
		`publisher.changed [g] g/c:p by it/boss {"changes":["team was \"Tests\""]} audited`,
		`subscription.changed [g] g/c/s by it/boss {"changes":["what depends on it was empty"]} audited`)

	fp := file()
	k := stage(t, c, site1, fp, "f")
	m := publish(t, c, request(site1, fp, ch))[0].Message
	publish(t, c, request(site1, fp, ch)) // which only repeats it
	w, _, err := c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: s.SubscriptionRef, At: now})
	want(t, "claim", err, nil)
	want(t, "requeue", c.Requeue(ctx, loader, s.SubscriptionRef, w.Message, now), nil)
	want(t, "requeue", c.Requeue(ctx, loader, s.SubscriptionRef, w.Message, now), nil) // which changes nothing
	reclaim(t, c, now.Add(2*day), 1, missed{s.SubscriptionRef: 1}, k)
	want(t, "withdraw", c.Withdraw(ctx, site1, ch, m, catalogue.Note{At: now, Author: site1.String(), Text: "Oops"}), nil)
	saw("messages", `message.published [g] g/c by `+site1.String()+` {"bytes":100,"message":"`+m+`","name":"f","publisher":"p"}`,
		`message.requeued [g] g/c/s by `+loader.String()+` {"message":"`+m+`"} audited`,
		`subscription.missed [g] g/c/s by panama {"files":1}`,
		`storage.reclaimed [] server by panama {"bytes":100,"files":1}`,
		`message.withdrawn [g] g/c by `+site1.String()+` {"message":"`+m+`","name":"f","reason":"Oops"} audited`)

	n := catalogue.Note{At: now, Author: "it/boss", Text: "Hm"}
	_, err = c.AddNote(ctx, catalogue.Subject{Channel: ch}, n)
	want(t, "note", err, nil)
	want(t, "silence", c.Silence(ctx, s.SubscriptionRef, now.Truncate(time.Second).Add(day), n), nil)
	want(t, "unsilence", c.Silence(ctx, s.SubscriptionRef, time.Time{}, n), nil)
	want(t, "reconfirm", c.Reconfirm(ctx, loader, s.SubscriptionRef, time.Time{}, n), nil)
	want(t, "end", c.EndSubscription(ctx, loader, s.SubscriptionRef, n), nil)
	want(t, "end", c.EndPublisher(ctx, p.PublisherRef, n), nil)
	saw("endings", `note.added [g] g/c by it/boss {"text":"Hm"}`,
		`subscription.silenced [g] g/c/s by it/boss {"note":"Hm","until":"`+now.Add(day).UTC().Format(time.RFC3339)+`"} audited`,
		`subscription.silenced [g] g/c/s by it/boss {"note":"Hm","until":null} audited`,
		`subscription.reconfirmed [g] g/c/s by it/boss {"note":"Hm"} audited`,
		`subscription.ended [g] g/c/s by it/boss {"reason":"Hm"} audited`,
		`publisher.ended [g] g/c:p by it/boss {"reason":"Hm"} audited`)
}

func eventPages(t *testing.T, c catalogue.Catalogue) {
	first := lastEvents(t, c, catalogue.EventQuery{After: catalogue.Latest})[0].ID
	for i, g := range []string{"isp", "", "billing", "isp", "isp"} {
		e := catalogue.Event{At: now.Add(time.Duration(i) * day), Type: fmt.Sprint("t", i), Group: g, Subject: "x", Actor: "a", Audited: i%2 == 0, Data: catalogue.Data{"n": i, "list": []any{"é", nil}}}
		want(t, "record", c.Record(ctx, e), nil)
	}
	list := func(q catalogue.EventQuery, w ...string) []catalogue.Event {
		t.Helper()
		es := lastEvents(t, c, q)
		var got []string
		for _, e := range es {
			got = append(got, e.Type)
		}
		if !slices.Equal(got, w) {
			t.Errorf("%+v: %v, want %v", q, got, w)
		}
		return es
	}
	all := list(catalogue.EventQuery{After: first}, "t0", "t1", "t2", "t3", "t4")
	if e := all[3]; !e.At.Equal(now.Add(3*day)) || e.Group != "isp" || e.Actor != "a" || e.Audited || e.Data.Text() != `{"list":["é",null],"n":3}` {
		t.Errorf("%+v", e)
	}
	list(catalogue.EventQuery{After: all[1].ID, Limit: 2}, "t2", "t3")
	list(catalogue.EventQuery{After: all[4].ID})
	list(catalogue.EventQuery{Newest: true, Limit: 2}, "t4", "t3")
	list(catalogue.EventQuery{Newest: true, After: all[3].ID, Limit: 2}, "t2", "t1")
	list(catalogue.EventQuery{Newest: true, Group: "isp", Limit: 2}, "t4", "t3")
	list(catalogue.EventQuery{Newest: true, Audited: true, Limit: 3}, "t4", "t2", "t0")
	list(catalogue.EventQuery{Newest: true, Group: "isp", Audited: true, Limit: 2}, "t4", "t0")
	list(catalogue.EventQuery{After: catalogue.Latest, Group: "billing"}, "t2")
	_, err := c.Events(ctx, catalogue.EventQuery{Group: "x", Limit: 1})
	want(t, "no such group", err, model.ErrNotFound)
	_, err = c.Events(ctx, catalogue.EventQuery{After: "x", Limit: 1})
	want(t, "no such event", err, model.ErrInvalid)

	prune := func(before time.Time, limit, w int) {
		t.Helper()
		if n, err := c.PruneEvents(ctx, before, limit); n != w || err != nil {
			t.Errorf("PruneEvents = %d, %v; want %d", n, err, w)
		}
	}
	prune(now.Add(-day), 1000, 0)
	for {
		if n, err := c.PruneEvents(ctx, now.Add(2*day), 3); err != nil || n < 3 {
			break
		}
	}
	list(catalogue.EventQuery{}, "t2", "t3", "t4")
	prune(now.Add(100*day), 2, 2)
	list(catalogue.EventQuery{}, "t4")
	list(catalogue.EventQuery{After: first}, "t4") // a reader that fell behind carries on
}

func announce(t *testing.T, c catalogue.Catalogue) {
	setRetention(t, c, catalogue.Retention{MinDays: 10})
	hours := 48.0
	p, err := c.ListPublishers(ctx, logs, catalogue.Page{Limit: 1})
	want(t, "publisher", err, nil)
	p[0].ExpectedGapHours, p[0].Accounts = &hours, []model.AccountRef{site1}
	want(t, "expect", c.UpdatePublisher(ctx, p[0], by), nil)
	name := p[0].String()
	after := lastEvents(t, c, catalogue.EventQuery{After: catalogue.Latest})[0].ID
	says := func(at time.Time, w ...string) {
		t.Helper()
		n, err := c.Announce(ctx, at)
		var got []string
		for _, e := range lastEvents(t, c, catalogue.EventQuery{After: after}) {
			after = e.ID
			if e.Type != "message.published" && !strings.HasSuffix(e.Type, "missed") && !strings.HasSuffix(e.Type, "changed") && !strings.HasPrefix(e.Type, "storage") && e.Actor == catalogue.Automatic {
				got = append(got, e.Type+" "+e.Subject)
			}
		}
		if !slices.Equal(got, w) || n != len(w) || err != nil {
			t.Errorf("at %s: %d, %v:\n%s\nwant\n%s", at.Sub(now), n, err, strings.Join(got, "\n"), strings.Join(w, "\n"))
		}
	}
	says(now)
	fp, k, m := publishAt(t, c, logs, now)
	want(t, "one collects it", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	says(now.Add(day))
	says(now.Add(3*day), "publisher.overdue "+name)
	says(now.Add(3 * day))
	says(now.Add(6*day), "subscription.late isp/logs/billing")
	says(now.Add(7 * day))
	reclaim(t, c, now.Add(11*day), 1, missed{logsBilling: 1}, k)
	fp, _, m = publishAt(t, c, logs, now.Add(11*day))
	says(now.Add(11*day), "publisher.current "+name, "subscription.missing_data isp/logs/billing")
	want(t, "back", c.Acknowledge(ctx, loader, logsBilling, m, fp, now.Add(12*day)), nil)
	says(now.Add(12*day), "subscription.current isp/logs/billing")

	// Reviews are announced once for each date.
	review := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	want(t, "acknowledge", c.Acknowledge(ctx, site2, logsArchive, m, fp, now), nil)
	p[0], err = c.GetPublisher(ctx, p[0].PublisherRef)
	want(t, "get", err, nil)
	p[0].ExpectedGapHours = nil
	want(t, "expect nothing", c.UpdatePublisher(ctx, p[0], by), nil)
	for _, d := range []time.Time{review, review.AddDate(1, 0, 0)} {
		want(t, "review", c.Reconfirm(ctx, loader, logsBilling, d, catalogue.Note{At: now, Author: "x", Text: "x"}), nil)
		says(d.Add(-time.Hour))
		says(d, "subscription.review_due isp/logs/billing")
		says(d.Add(time.Hour))
	}
	want(t, "end", c.EndSubscription(ctx, loader, logsBilling, because("x")), nil)
	says(review.AddDate(9, 0, 0))
}

func administrators(t *testing.T, c catalogue.Catalogue) {
	list := func(w ...model.AccountRef) {
		t.Helper()
		if got, err := c.Administrators(ctx); err != nil || !slices.Equal(got, w) {
			t.Errorf("Administrators = %v, %v; want %v", got, err, w)
		}
	}
	list()
	want(t, "one that is not", c.RemoveAdministrator(ctx, site1, by), model.ErrNotFound)
	want(t, "nobody", c.RemoveAdministrator(ctx, account("isp/x"), by), model.ErrNotFound)
	want(t, "add", c.MakeAdministrator(ctx, site1, by), nil)
	want(t, "add again", c.MakeAdministrator(ctx, site1, by), nil)
	want(t, "remove the last", c.RemoveAdministrator(ctx, site1, by), model.ErrLastAdministrator)
	want(t, "add another", c.MakeAdministrator(ctx, loader, by), nil)
	list(loader, site1)
	l, err := c.GetAccount(ctx, loader)
	want(t, "get", err, nil)
	l.Disabled = true
	want(t, "disable it", c.UpdateAccount(ctx, l, by), nil)
	want(t, "remove the only one who can sign in", c.RemoveAdministrator(ctx, site1, by), model.ErrLastAdministrator)
	want(t, "remove the disabled one", c.RemoveAdministrator(ctx, loader, by), nil)
	list(site1)
	if es := lastEvents(t, c, catalogue.EventQuery{Newest: true, Limit: 1}); es[0].Type != "administrator.removed" || es[0].Group != "" || es[0].Subject != loader.String() || !es[0].Audited {
		t.Errorf("the last event is %+v", es)
	}
}

func managers(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	boss := account("billing/reader2")
	want(t, "account", c.CreateAccount(ctx, catalogue.Account{AccountRef: boss, Kind: catalogue.Person, Created: by}), nil)
	fp, _, m := publishAt(t, c, logs, now)
	_, _, m2 := publishAt(t, c, logs, now)
	want(t, "acknowledge", c.Acknowledge(ctx, loader, logsBilling, m, fp, now), nil)
	claim(t, c, loader, "", m)

	manages := func(a model.AccountRef, group string, w bool) {
		t.Helper()
		if got, err := c.Manages(ctx, a, group); got != w || err != nil {
			t.Errorf("Manages(%s, %s) = %v, %v; want %v", a, group, got, err, w)
		}
	}
	try := func(what string, w error) {
		t.Helper()
		_, err := c.Claimed(ctx, boss, jobs, 9)
		want(t, what+": see claims", err, w)
		want(t, what+": requeue", c.Requeue(ctx, boss, jobs, m, now), w)
		want(t, what+": reconfirm", c.Reconfirm(ctx, boss, logsArchive, now, because("x")), w)
	}
	try("before", model.ErrNotSubscriber)
	want(t, "before: withdraw", c.Withdraw(ctx, boss, logs, m2, because("x")), model.ErrNotPublisher)
	manages(boss, "isp", false)

	grant := catalogue.Grant{ID: "1", Account: boss, Role: catalogue.ChannelManager, Group: "isp", Created: by}
	want(t, "grant", c.GrantRole(ctx, grant), nil)
	grant.ID = "2"
	want(t, "grant again", c.GrantRole(ctx, grant), model.ErrExists)
	for what, g := range map[string]catalogue.Grant{
		"no such role":    {ID: "3", Account: boss, Role: "viewer", Group: "isp"},
		"no such group":   {ID: "3", Account: boss, Role: catalogue.ChannelManager, Group: "x"},
		"no such account": {ID: "3", Account: account("isp/x"), Role: catalogue.ChannelManager, Group: "isp"},
	} {
		w := model.ErrNotFound
		if what == "no such role" {
			w = model.ErrInvalid
		}
		want(t, what, c.GrantRole(ctx, g), w)
	}
	manages(boss, "isp", true)
	manages(boss, "billing", false)
	roles, err := c.Roles(ctx, boss)
	if err != nil || !slices.Equal(roles, []catalogue.Role{{Role: catalogue.ChannelManager, On: "isp"}}) {
		t.Errorf("roles are %v, %v", roles, err)
	}
	try("as manager", nil)
	want(t, "withdraw", c.Withdraw(ctx, boss, logs, m2, because("x")), nil)
	want(t, "end", c.EndSubscription(ctx, boss, logsArchive, because("x")), nil)
	// It is not a licence to collect.
	_, err = c.Pending(ctx, boss, logsBilling, "", 1)
	want(t, "collect", err, model.ErrNotSubscriber)
	want(t, "in another group", c.EndSubscription(ctx, boss, usageLoad, because("x")), model.ErrNotSubscriber)

	gs, err := c.ListGrants(ctx, "isp")
	if err != nil || len(gs) != 1 || gs[0].ID != "1" || gs[0].Account != boss || gs[0].Role != catalogue.ChannelManager || gs[0].Group != "isp" || !gs[0].Created.At.Equal(by.At) || gs[0].Created.By != by.By {
		t.Errorf("ListGrants = %+v, %v", gs, err)
	}
	_, err = c.ListGrants(ctx, "x")
	want(t, "grants of nothing", err, model.ErrNotFound)
	want(t, "revoke it from another group", c.RevokeRole(ctx, "billing", "1", by), model.ErrNotFound)
	want(t, "revoke", c.RevokeRole(ctx, "isp", "1", by), nil)
	want(t, "revoke again", c.RevokeRole(ctx, "isp", "1", by), model.ErrNotFound)
	manages(boss, "isp", false)
	_, err = c.Claimed(ctx, boss, jobs, 9)
	want(t, "afterwards", err, model.ErrNotSubscriber)
	manages(site1, "isp", false)
	want(t, "administrator", c.MakeAdministrator(ctx, site1, by), nil)
	manages(site1, "billing", true)
}

func clock(t *testing.T, c catalogue.Catalogue) {
	if k, err := c.Clock(ctx); err != nil || k != (catalogue.Clock{}) {
		t.Errorf("at first, Clock = %+v, %v", k, err)
	}
	for _, w := range []catalogue.Clock{{Trusted: now}, {Trusted: now, Detected: now.Add(9 * day), Waited: time.Hour}, {Trusted: now.Add(day)}} {
		want(t, "set", c.SetClock(ctx, w), nil)
		if k, err := c.Clock(ctx); err != nil || !k.Trusted.Equal(w.Trusted) || !k.Detected.Equal(w.Detected) || k.Waited != w.Waited {
			t.Errorf("Clock = %+v, %v; want %+v", k, err, w)
		}
	}
}
