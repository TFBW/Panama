package api_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
)

const manager = "isp/colleague"

// withManager makes one of the usual accounts the channel manager of isp.
func withManager(t *testing.T) (f *fixture, grant string) {
	f = withAdmin(t)
	var g struct{ ID string }
	f.decode(f.want("grant", f.post(admin, "/v1/isp/-/roles", `{"account":"isp/colleague","role":"channel_manager"}`), 201, `"granted_by":"it/admin"`), &g)
	return f, g.ID
}

func TestChannelManager(t *testing.T) {
	f, grant := withManager(t)
	about := `"purpose":"P","team":"T"`
	id := f.send([]byte("x"), "x")

	// Everything about the channels of its own group.
	f.want("channel", f.post(manager, "/v1/isp/-/channels", `{"name":"new",`+about+`}`), 201, `"created_by":"isp/colleague"`)
	f.want("change it", f.patch(manager, "/v1/isp/new", `"1"`, `{"team":"X"}`), 200, "")
	f.want("publisher", f.post(manager, "/v1/isp/new/publishers", `{"name":"p",`+about+`,"accounts":["billing/sender"]}`), 201, "")
	f.want("change it", f.patch(manager, "/v1/isp/new/publishers/p", `"1"`, `{"team":"X"}`), 200, "")
	f.want("subscription", f.post(manager, "/v1/isp/new/subscriptions", `{"name":"s",`+about+`,"accounts":["billing/reader"]}`), 201, "")
	f.want("change it", f.patch(manager, "/v1/isp/new/subscriptions/s", `"1"`, `{"team":"X"}`), 200, "")
	f.want("silence it", f.post(manager, "/v1/isp/new/subscriptions/s/silence", `{"until":null,"note":"x"}`), 200, "")
	f.want("reconfirm it", f.do(manager, "POST", "/v1/isp/new/subscriptions/s/reconfirm", nil), 200, "")
	f.want("end it", f.post(manager, "/v1/isp/new/subscriptions/s/end", `{"reason":"x"}`), 200, "")
	f.want("end the publisher", f.post(manager, "/v1/isp/new/publishers/p/end", `{"reason":"x"}`), 200, "")
	f.want("withdraw", f.post(manager, messages+"/"+id+"/withdraw", `{"reason":"x"}`), 200, "")
	for _, p := range []string{"/v1/isp/-/accounts", "/v1/isp/-/accounts/site", "/v1/isp/-/roles", "/v1/isp/-/events", "/v1/isp/-/audit"} {
		f.want(p, f.do(manager, "GET", p, nil), 200, "")
		f.want(p, f.do(site, "GET", p, nil), 403, "channel manager of isp")
	}
	f.want("who am I", f.do(manager, "GET", "/v1/~", nil), 200, `{"role":"channel_manager","on":"isp"}`)

	// Nothing else: not other groups, nor accounts, nor its own promotion.
	for _, c := range [][3]string{
		{"POST", "/v1/billing/-/channels", `{"name":"new",` + about + `}`},
		{"PATCH", "/v1/billing/usage", `{}`},
		{"POST", "/v1/billing/usage/publishers", `{"name":"p",` + about + `,"accounts":["isp/colleague"]}`},
		{"POST", "/v1/billing/usage/publishers/routine/end", `{"reason":"x"}`},
		{"POST", "/v1/billing/usage/subscriptions/archive/silence", `{"until":null,"note":"x"}`},
		{"POST", "/v1/billing/usage/subscriptions/archive/end", `{"reason":"x"}`},
		{"POST", "/v1/billing/usage/subscriptions/archive/reconfirm", `{}`},
		{"GET", "/v1/billing/-/accounts", ""},
		{"GET", "/v1/billing/-/audit", ""},
		{"GET", "/v1/billing/-/events", ""},
		{"GET", "/v1/billing/-/roles", ""},
		{"POST", "/v1/isp/-/accounts", `{"name":"x","kind":"system"}`},
		{"PATCH", "/v1/isp/-/accounts/site", `{}`},
		{"GET", "/v1/isp/-/accounts/site/credentials", ""},
		{"POST", "/v1/isp/-/accounts/site/credentials", `{"type":"secret","title":"x"}`},
		{"PATCH", "/v1/isp/-", `{}`},
		{"POST", "/v1/-/groups", `{"name":"x"}`},
		{"POST", "/v1/isp/-/roles", `{"account":"isp/site","role":"channel_manager"}`},
		{"DELETE", "/v1/isp/-/roles/" + grant, ""},
		{"GET", "/v1/-/audit", ""},
		{"GET", "/v1/-/events", ""},
		{"GET", "/v1/-/administrators", ""},
		{"POST", "/v1/-/administrators", `{"account":"isp/colleague"}`},
		{"DELETE", "/v1/-/administrators/it/admin", ""},
		{"GET", "/v1/-/clock", ""},
		{"POST", "/v1/-/clock/accept", ""},
	} {
		types := map[string]string{"PATCH": "application/merge-patch+json", "POST": "application/json"}
		f.want(c[0]+" "+c[1], f.do(manager, c[0], c[1], []byte(c[2]), header("Content-Type", types[c[0]]), header("If-Match", `"1"`)), 403, "")
	}
	// Managing a channel is not collecting from it.
	f.want("collect", f.do(manager, "GET", archive, nil), 403, "not a subscriber")

	f.want("revoke", f.do(admin, "DELETE", "/v1/isp/-/roles/"+grant, nil), 204, nothing)
	f.want("afterwards", f.patch(manager, "/v1/isp/new", `"2"`, `{}`), 403, "")
	f.want("a group that does not exist", f.do(admin, "GET", "/v1/x/-/roles", nil), 404, "")
}

func TestGrantingRoles(t *testing.T) {
	f, _ := withManager(t)
	for body, w := range map[string]struct {
		status int
		text   string
	}{
		`{"account":"isp/colleague","role":"channel_manager"}`: {409, "exists"},
		`{"account":"isp/site","role":"viewer"}`:               {422, `"field":"role"`},
		`{"account":"isp/nobody","role":"channel_manager"}`:    {422, `"field":"account"`},
		`{"account":"site","role":"channel_manager"}`:          {422, `"field":"account"`},
		`{"role":"channel_manager"}`:                           {422, `"field":"account"`},
	} {
		f.want(body, f.ask(admin, "/v1/isp/-/roles", body), w.status, w.text)
	}
	f.want("no such role", f.do(admin, "DELETE", "/v1/isp/-/roles/x", nil), 404, "")

	f.want("list", f.do(admin, "GET", "/v1/-/administrators", nil), 200, `["it/admin"]`)
	f.want("add", f.post(admin, "/v1/-/administrators", `{"account":"isp/site"}`), 204, nothing)
	f.want("add nobody", f.ask(admin, "/v1/-/administrators", `{"account":"isp/x"}`), 422, `"field":"account"`)
	f.want("list", f.do(site, "GET", "/v1/-/administrators", nil), 200, `["isp/site","it/admin"]`)
	f.want("step down", f.do(admin, "DELETE", "/v1/-/administrators/it/admin", nil), 204, nothing)
	f.want("again", f.do(site, "DELETE", "/v1/-/administrators/it/admin", nil), 404, "")
	f.want("the last", f.do(site, "DELETE", "/v1/-/administrators/isp/site", nil), 409, "last administrator")
	f.want("a former administrator", f.do(admin, "GET", "/v1/-/administrators", nil), 403, "")
}

func TestRolesOfAnAccount(t *testing.T) {
	f, _ := withManager(t)
	about := `"purpose":"P","team":"T"`
	const roles = "/v1/isp/-/accounts/site/roles"
	f.want("elsewhere", f.post(admin, "/v1/billing/usage/subscriptions", `{"name":"s",`+about+`,"accounts":["isp/site"]}`), 201, "")
	f.want("a manager", f.do(manager, "GET", roles, nil), 200, `[{"role":"publisher","on":"billing/usage"},{"role":"publisher","on":"isp/logs"},{"role":"subscriber","on":"billing/usage/s"}]`)
	f.want("itself", f.do(site, "GET", roles, nil), 403, "")
	f.want("another group", f.do(manager, "GET", "/v1/billing/-/accounts/reader/roles", nil), 403, "")
	f.want("nobody", f.do(admin, "GET", "/v1/isp/-/accounts/x/roles", nil), 404, "")
	f.want("nothing", f.do(admin, "GET", "/v1/it/-/accounts/admin/roles", nil), 200, "[]")
}

type eventPage struct {
	Items []struct {
		ID, Type, Subject, Account string
		Data                       map[string]any
	}
	Next *string
}

func (p eventPage) String() string {
	var out []string
	for _, e := range p.Items {
		out = append(out, e.Type+" "+e.Subject+" "+e.Account)
	}
	return strings.Join(out, "; ")
}

func TestEventsAndAudit(t *testing.T) {
	f, _ := withManager(t)
	get := func(as, path string) (p eventPage) {
		t.Helper()
		f.decode(f.want(path, f.do(as, "GET", path, nil), 200, `"items"`), &p)
		return p
	}
	now := get(admin, "/v1/-/events?after=latest")
	if now.String() != "" {
		t.Errorf("since now: %s", now)
	}
	start := *now.Next
	if p := get(manager, "/v1/isp/-/events?after="+start); p.String() != "" || p.Next == nil || *p.Next != start {
		t.Errorf("nothing has happened yet: %s, %v", p, p.Next)
	}
	id := f.send([]byte("x"), "x")
	f.want("silence", f.post(admin, archivePath+"/silence", `{"until":null,"note":"Because"}`), 200, "")
	f.want("elsewhere", f.patch(admin, "/v1/billing/usage", `"1"`, `{"team":"X"}`), 200, "")

	const both = "message.published isp/logs isp/site; subscription.silenced isp/logs/archive it/admin"
	p := get(manager, "/v1/isp/-/events?after="+start)
	if p.String() != both || p.Items[0].Data["message"] != id {
		t.Errorf("events: %s", p)
	}
	if q := get(manager, "/v1/isp/-/events?limit=1&after="+start); q.String() != "message.published isp/logs isp/site" {
		t.Errorf("one event: %s", q)
	} else if q := get(manager, "/v1/isp/-/events?after="+*q.Next); q.String() != "subscription.silenced isp/logs/archive it/admin" {
		t.Errorf("the next: %s", q)
	}
	if q := get(admin, "/v1/-/events?after="+start); q.String() != both+"; channel.changed billing/usage it/admin" {
		t.Errorf("for the server: %s", q)
	}
	audit := get(manager, "/v1/isp/-/audit?limit=2")
	if audit.String() != "subscription.silenced isp/logs/archive it/admin; role.granted isp/colleague it/admin" || audit.Next == nil {
		t.Errorf("audit: %s", audit)
	}
	if q := get(manager, "/v1/isp/-/audit?after="+*audit.Next); strings.Contains(q.String(), "silenced") || len(q.Items) == 0 || q.Next != nil {
		t.Errorf("more of it: %s", q)
	}
	if q := get(admin, "/v1/-/audit?limit=1"); q.String() != "channel.changed billing/usage it/admin" {
		t.Errorf("audit of the server: %s", q)
	}
	f.want("bad place", f.do(admin, "GET", "/v1/-/events?after=x", nil), 400, "")
	f.want("bad place", f.do(admin, "GET", "/v1/-/audit?after=latest", nil), 400, "")
	f.want("bad wait", f.do(admin, "GET", "/v1/-/events?wait=x", nil), 400, "")

	// Waiting ends when something happens, and when the time is up.
	begun := time.Now()
	go func() {
		time.Sleep(300 * time.Millisecond)
		f.storage.Catalogue.Record(ctx, catalogue.Event{At: time.Now(), Type: "test", Group: "isp", Subject: "x", Actor: "y"})
	}()
	if q := get(manager, "/v1/isp/-/events?wait=30&after="+*p.Next); q.String() != "test x y" || time.Since(begun) > 10*time.Second {
		t.Errorf("after %s: %s", time.Since(begun), q)
	}
	begun = time.Now()
	if q := get(admin, "/v1/billing/-/events?wait=1&after="+start+"0000"); q.String() != "" || time.Since(begun) < time.Second {
		t.Errorf("after %s: %s", time.Since(begun), q)
	}
}

func TestClock(t *testing.T) {
	f := withAdmin(t)
	started := time.Now()
	f.storage.Running = func() time.Duration { return time.Since(started) }
	f.storage.Settings = core.DefaultSettings
	f.must(f.storage.WatchClock(ctx))
	f.has("all is well", f.do(admin, "GET", "/v1/-/clock", nil), `{"jump_seconds":0,"detected":null,"accepted_at":null}`)
	f.want("nothing to accept", f.do(admin, "POST", "/v1/-/clock/accept", nil), 409, "agrees")
	f.later(100 * days)
	f.must(f.storage.WatchClock(ctx))
	var c struct {
		Jump     int64 `json:"jump_seconds"`
		Time     time.Time
		Trusted  time.Time `json:"trusted_time"`
		Accepted time.Time `json:"accepted_at"`
	}
	f.decode(f.want("a jump", f.do(admin, "GET", "/v1/-/clock", nil), 200, `"detected":"2`), &c)
	const jump = 100 * 86400
	if d := c.Time.Sub(c.Trusted).Seconds(); c.Jump < jump-1 || c.Jump > jump || d < jump-2 || d > jump+2 || c.Accepted.Sub(c.Time) < 71*time.Hour {
		t.Errorf("%+v", c)
	}
	f.has("accept it", f.want("accept it", f.do(admin, "POST", "/v1/-/clock/accept", nil), 200, ""), `{"jump_seconds":0,"detected":null}`)
	var p eventPage
	f.decode(f.do(admin, "GET", "/v1/-/audit?limit=1", nil), &p)
	if fmt.Sprint(p) != "clock.accepted server it/admin" {
		t.Errorf("the audit log says %s", p)
	}
}
