package cataloguetest

import (
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func sessions(t *testing.T, c catalogue.Catalogue) {
	alice, bob := account("isp/alice"), account("isp/bob")
	for _, a := range []model.AccountRef{alice, bob} {
		want(t, "create", c.CreateAccount(ctx, catalogue.Account{AccountRef: a, Kind: catalogue.Person, Created: by}), nil)
	}
	limits := catalogue.SessionLimits{Idle: time.Hour, Total: 3 * time.Hour}
	hash := func(n byte) [32]byte { return [32]byte{n} }
	set := func(a model.AccountRef, h string, keep byte) error {
		return c.SetPassword(ctx, a, catalogue.Password{Hash: h, Changed: by}, hash(keep))
	}
	start := func(a model.AccountRef, n byte, h string) error {
		return c.StartSession(ctx, catalogue.Session{Account: a, Hash: hash(n), Started: now, From: "10.0.0.1"}, h)
	}
	use := func(what string, n byte, at time.Time, w error) {
		t.Helper()
		a, temporary, err := c.UseSession(ctx, hash(n), at, limits)
		want(t, what, err, w)
		if err == nil && (a.AccountRef != alice && a.AccountRef != bob || a.Kind != catalogue.Person || temporary) {
			t.Errorf("%s: %+v, %v", what, a, temporary)
		}
	}

	// Passwords.
	_, err := c.GetPassword(ctx, alice)
	want(t, "no password", err, model.ErrBadSecret)
	_, err = c.GetPassword(ctx, account("isp/nobody"))
	want(t, "nobody", err, model.ErrBadSecret)
	want(t, "session without a password", start(alice, 1, ""), model.ErrBadSecret)
	want(t, "a system", set(site1, "h", 0), model.ErrNotPerson)
	want(t, "nobody", set(account("isp/nobody"), "h", 0), model.ErrNotFound)
	want(t, "set", set(alice, "h1", 0), nil)
	want(t, "set", set(bob, "h1", 0), nil)
	if p, err := c.GetPassword(ctx, alice); err != nil || p.Hash != "h1" || p.Temporary || !p.Expires.IsZero() || !p.Changed.At.Equal(by.At) || p.Changed.By != by.By {
		t.Errorf("GetPassword = %+v, %v", p, err)
	}

	// How long a session lasts.
	want(t, "the password was changed meanwhile", start(alice, 1, "h0"), model.ErrBadSecret)
	want(t, "start", start(alice, 1, "h1"), nil)
	use("no such session", 9, now, model.ErrNoSession)
	use("at once", 1, now, nil)
	use("within a minute, which is not recorded", 1, now.Add(59*time.Second), nil)
	use("just before it is idle for too long", 1, now.Add(time.Hour-time.Millisecond), nil)
	use("later, because it was used", 1, now.Add(2*time.Hour-2*time.Millisecond), nil)
	use("with a clock that went back", 1, now.Add(-time.Hour), nil)
	use("just before the end", 1, now.Add(3*time.Hour-3*time.Millisecond), nil)
	use("after the end, though it was in use", 1, now.Add(3*time.Hour), model.ErrNoSession)
	want(t, "start", start(alice, 2, "h1"), nil)
	use("idle", 2, now.Add(time.Hour), model.ErrNoSession)
	want(t, "prune nothing", c.PruneSessions(ctx, now.Add(time.Hour-time.Millisecond), limits), nil)
	use("still there", 2, now, nil)
	want(t, "prune", c.PruneSessions(ctx, now.Add(time.Hour), limits), nil)
	use("pruned", 2, now, model.ErrNoSession)
	use("in use, so not pruned", 1, now.Add(time.Hour), nil)

	// Ways for it to end.
	want(t, "start", start(alice, 3, "h1"), nil)
	want(t, "start", start(alice, 4, "h1"), nil)
	want(t, "start", start(bob, 5, "h1"), nil)
	want(t, "end", c.EndSession(ctx, hash(3)), nil)
	want(t, "end again", c.EndSession(ctx, hash(3)), nil)
	use("ended", 3, now, model.ErrNoSession)
	want(t, "start", start(alice, 3, "h1"), nil)
	want(t, "change password", set(alice, "h2", 4), nil)
	use("another session", 3, now, model.ErrNoSession)
	use("the one that changed it", 4, now, nil)
	use("somebody else", 5, now, nil)
	want(t, "the old password", start(alice, 3, "h1"), model.ErrBadSecret)

	// A temporary password.
	p := catalogue.Password{Hash: "t", Temporary: true, Expires: now.Add(day), Changed: by}
	want(t, "reset", c.SetPassword(ctx, bob, p, hash(0)), nil)
	use("the session from before", 5, now, model.ErrNoSession)
	if got, err := c.GetPassword(ctx, bob); err != nil || !got.Temporary || !got.Expires.Equal(p.Expires) {
		t.Errorf("GetPassword = %+v, %v", got, err)
	}
	want(t, "start", start(bob, 5, "t"), nil)
	if _, temporary, err := c.UseSession(ctx, hash(5), now, limits); err != nil || !temporary {
		t.Errorf("UseSession = %v, %v", temporary, err)
	}
	want(t, "choose", set(bob, "h3", 5), nil)
	use("no longer temporary", 5, now, nil)

	// An account that is disabled, or no longer a person's.
	change := func(a model.AccountRef, f func(*catalogue.Account)) {
		t.Helper()
		x, err := c.GetAccount(ctx, a)
		want(t, "get", err, nil)
		f(&x)
		want(t, "update", c.UpdateAccount(ctx, x, by), nil)
	}
	change(alice, func(a *catalogue.Account) { a.Title = "Alice" })
	use("that makes no difference", 4, now, nil)
	change(alice, func(a *catalogue.Account) { a.Disabled = true })
	use("disabled", 4, now, model.ErrNoSession)
	_, err = c.GetPassword(ctx, alice)
	want(t, "password while disabled", err, model.ErrBadSecret)
	want(t, "start while disabled", start(alice, 6, "h2"), model.ErrBadSecret)
	change(alice, func(a *catalogue.Account) { a.Disabled = false })
	use("the session does not come back", 4, now, model.ErrNoSession)
	want(t, "the password does", start(alice, 6, "h2"), nil)
	change(bob, func(a *catalogue.Account) { a.Kind = catalogue.System })
	use("a system", 5, now, model.ErrNoSession)
	change(bob, func(a *catalogue.Account) { a.Kind = catalogue.Person })
	_, err = c.GetPassword(ctx, bob)
	want(t, "the password of what was a system", err, model.ErrBadSecret)

	es, err := c.Events(ctx, catalogue.EventQuery{Audited: true, Limit: 200})
	want(t, "events", err, nil)
	n := map[string]int{}
	for _, e := range es {
		n[e.Type]++
	}
	if n["password.changed"] != 4 || n["password.reset"] != 1 || n["session.started"] != 8 {
		t.Errorf("on record are %v", n)
	}
}
