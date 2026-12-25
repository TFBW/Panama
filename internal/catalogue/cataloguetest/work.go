package cataloguetest

import (
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// jobs is a queue on the logs channel, with two subscribers.
var jobs = model.SubscriptionRef{ChannelRef: logs, Subscription: "jobs"}

func makeQueue(t *testing.T, c catalogue.Catalogue) {
	t.Helper()
	s := subscribe(jobs, site2, loader)
	s.Queue = true
	want(t, "create queue", c.CreateSubscription(ctx, s), nil)
}

// send publishes n files to the logs, and returns the message IDs.
func send(t *testing.T, c catalogue.Catalogue, n int) (ids []string) {
	t.Helper()
	for range n {
		fp := file()
		stage(t, c, site1, fp, "")
		ids = append(ids, publish(t, c, request(site1, fp, logs))[0].Message)
	}
	return ids
}

// claim makes a claim that must succeed, and must get the message named.
func claim(t *testing.T, c catalogue.Catalogue, by model.AccountRef, worker, message string) catalogue.Work {
	t.Helper()
	w, ok, err := c.Claim(ctx, catalogue.Claim{Account: by, Subscription: jobs, Worker: worker, At: now})
	if err != nil || !ok || w.Message != message {
		t.Fatalf("Claim = %+v, %v, %v; want message %s", w, ok, err, message)
	}
	return w
}

func wantNothingToClaim(t *testing.T, c catalogue.Catalogue) {
	t.Helper()
	if w, ok, err := c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: jobs, At: now}); ok || err != nil {
		t.Errorf("Claim = %+v, %v, %v; want nothing", w, ok, err)
	}
}

func items(ws []catalogue.Work) (out []string) {
	for _, w := range ws {
		out = append(out, w.Item)
	}
	return out
}

func wantWork(t *testing.T, c catalogue.Catalogue, by model.AccountRef, want ...string) {
	t.Helper()
	if ws, err := c.Work(ctx, by, 100); err != nil || !slices.Equal(items(ws), want) {
		t.Errorf("work of %s is %v, %v; want %v", by, items(ws), err, want)
	}
}

func queue(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	wantNothingToClaim(t, c)
	ids := send(t, c, 3)
	wantPending(t, c, jobs, ids...)

	a := claim(t, c, loader, "node-7", ids[0])
	if a.Subscription != jobs || a.Account != loader || a.Worker != "node-7" || !a.Claimed.Equal(now) || a.Claims != 1 || a.Item == "" ||
		a.Publisher != "sites" || a.Fingerprint.Length != 100 || a.Content == "" {
		t.Errorf("claimed %+v", a)
	}
	b := claim(t, c, site2, "", ids[1])
	d := claim(t, c, loader, "node-8", ids[2])
	wantNothingToClaim(t, c)
	wantPending(t, c, jobs)
	wantWork(t, c, loader, a.Item, d.Item)
	wantWork(t, c, site2, b.Item)
	if ws, err := c.Work(ctx, loader, 1); err != nil || !slices.Equal(items(ws), []string{a.Item}) {
		t.Errorf("a short list is %v, %v", ws, err)
	}
	wantPending(t, c, logsArchive, ids...) // which has nothing to do with it

	s, err := c.GetSubscription(ctx, jobs)
	if err != nil || !s.Queue || s.Backlog.Messages != 3 || s.Backlog.Claimed != 3 || s.Backlog.Bytes != 300 {
		t.Errorf("queue is %+v, %v", s, err)
	}

	// Finish one, twice.
	at := now.Add(time.Minute)
	wrong := file()
	want(t, "finish with the wrong fingerprint", c.FinishWork(ctx, loader, a.Item, &wrong, at), model.ErrMismatch)
	want(t, "finish somebody else's", c.FinishWork(ctx, site2, a.Item, nil, at), model.ErrNotFound)
	want(t, "finish", c.FinishWork(ctx, loader, a.Item, &a.Fingerprint, at), nil)
	want(t, "finish again", c.FinishWork(ctx, loader, a.Item, nil, at), nil)
	want(t, "finish nothing", c.FinishWork(ctx, loader, "x", nil, at), model.ErrNotFound)
	wantWork(t, c, loader, d.Item)
	wantNothingToClaim(t, c)
	if s, _ := c.GetSubscription(ctx, jobs); s.Backlog.Messages != 2 || s.Backlog.Claimed != 2 {
		t.Errorf("backlog is %+v", s.Backlog)
	}

	// Fetching is for the owner only, and only until it is finished.
	w, err := c.FetchWork(ctx, loader, d.Item, at)
	if err != nil || w.Item != d.Item || !w.Fetched.Equal(at) || w.Content != d.Content {
		t.Errorf("FetchWork = %+v, %v", w, err)
	}
	_, err = c.FetchWork(ctx, site2, d.Item, at)
	want(t, "fetch somebody else's", err, model.ErrNotFound)
	_, err = c.FetchWork(ctx, loader, a.Item, at)
	want(t, "fetch what is finished", err, model.ErrNotFound)
}

func requeue(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	ids := send(t, c, 3)
	at := now.Add(time.Hour)
	a := claim(t, c, loader, "slow", ids[0])
	b := claim(t, c, loader, "", ids[1])

	// A dead worker's job goes back to the front, and is then someone else's.
	want(t, "requeue", c.Requeue(ctx, site2, jobs, ids[0], at), nil)
	want(t, "requeue again", c.Requeue(ctx, site2, jobs, ids[0], at), nil)
	wantPending(t, c, jobs, ids[0], ids[2])
	wantWork(t, c, loader, b.Item)
	again := claim(t, c, site2, "", ids[0])
	if again.Item == a.Item || again.Claims != 2 {
		t.Errorf("claimed again: %+v", again)
	}
	want(t, "the slow worker finishes", c.FinishWork(ctx, loader, a.Item, nil, at), model.ErrNotFound)
	_, err := c.FetchWork(ctx, loader, a.Item, at)
	want(t, "the slow worker fetches", err, model.ErrNotFound)
	wantWork(t, c, site2, again.Item)

	// Finished work can be done again too, by the same account or another.
	want(t, "finish", c.FinishWork(ctx, loader, b.Item, nil, at), nil)
	want(t, "requeue what was finished", c.Requeue(ctx, loader, jobs, ids[1], at), nil)
	want(t, "finish the finished item again", c.FinishWork(ctx, loader, b.Item, nil, at), nil)
	wantPending(t, c, jobs, ids[1], ids[2])
	if w := claim(t, c, loader, "", ids[1]); w.Claims != 2 {
		t.Errorf("claimed again: %+v", w)
	}

	// Who may ask, and who may see.
	boss := account("billing/boss")
	want(t, "account", c.CreateAccount(ctx, catalogue.Account{AccountRef: boss, Kind: catalogue.Person}), nil)
	want(t, "requeue as nobody much", c.Requeue(ctx, boss, jobs, ids[0], at), model.ErrNotSubscriber)
	_, err = c.Claimed(ctx, boss, jobs, 9)
	want(t, "look as nobody much", err, model.ErrNotSubscriber)
	want(t, "administrator", c.MakeAdministrator(ctx, boss, by), nil)
	ws, err := c.Claimed(ctx, boss, jobs, 9)
	if err != nil || len(ws) != 2 || ws[0].Item != again.Item || ws[0].Account != site2 || ws[1].Account != loader {
		t.Errorf("Claimed = %+v, %v", ws, err)
	}
	if ws, err := c.Claimed(ctx, loader, jobs, 1); err != nil || len(ws) != 1 {
		t.Errorf("a short list is %+v, %v", ws, err)
	}
	want(t, "requeue as administrator", c.Requeue(ctx, boss, jobs, ids[0], at), nil)
	_, _, err = c.Claim(ctx, catalogue.Claim{Account: boss, Subscription: jobs, At: at})
	want(t, "administrators do not get work", err, model.ErrNotSubscriber)
	want(t, "requeue nothing", c.Requeue(ctx, loader, jobs, "x", at), model.ErrNotFound)
}

// Queues and other subscriptions must not be mistaken for each other.
func queueOrNot(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	ids := send(t, c, 2)
	_, _, err := c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: logsBilling, At: now})
	want(t, "claim from what is not a queue", err, model.ErrNotQueue)
	want(t, "requeue in what is not a queue", c.Requeue(ctx, loader, logsBilling, ids[0], now), model.ErrNotQueue)
	_, _, err = c.Claim(ctx, catalogue.Claim{Account: stranger, Subscription: jobs, At: now})
	want(t, "claim as a stranger", err, model.ErrNotSubscriber)
	_, _, err = c.Claim(ctx, catalogue.Claim{Account: loader, Subscription: jobs, Worker: "a b", At: now})
	want(t, "bad worker", err, model.ErrInvalid)

	collect := func(what, id string, w error) {
		t.Helper()
		p := pending(t, c, logsArchive)
		_, err := c.Fetch(ctx, loader, jobs, id, now)
		want(t, "fetch "+what, err, w)
		want(t, "acknowledge "+what, c.Acknowledge(ctx, loader, jobs, id, p[slices.IndexFunc(p, func(p catalogue.Pending) bool { return p.Message == id })].Fingerprint, now), w)
	}
	collect("without claiming", ids[0], model.ErrClaimFirst)

	setQueue := func(on bool, accounts ...model.AccountRef) {
		t.Helper()
		s, err := c.GetSubscription(ctx, jobs)
		want(t, "get", err, nil)
		s.Queue, s.Accounts = on, accounts
		want(t, "update", c.UpdateSubscription(ctx, s, by), nil)
	}
	// Claimed work survives the subscription ceasing to be a queue.
	w := claim(t, c, loader, "", ids[0])
	setQueue(false, loader)
	collect("what was claimed", ids[0], model.ErrClaimFirst)
	collect("the rest", ids[1], nil)
	wantWork(t, c, loader, w.Item)
	want(t, "requeue what was claimed", c.Requeue(ctx, loader, jobs, ids[0], now), nil)
	collect("what was requeued", ids[0], nil)

	// Ceasing to be a subscriber stops access to the content at once.
	setQueue(true, loader)
	id := send(t, c, 1)[0]
	w = claim(t, c, loader, "", id)
	setQueue(true, site2)
	_, err = c.FetchWork(ctx, loader, w.Item, now)
	want(t, "fetch as a former subscriber", err, model.ErrNotSubscriber)
}

// However many workers there are, each message goes to exactly one.
func concurrentClaims(t *testing.T, c catalogue.Catalogue) {
	makeQueue(t, c)
	const n, workers = 60, 12
	ids := send(t, c, n)
	var mu sync.Mutex
	got := map[string]int{}
	var wg sync.WaitGroup
	for i := range workers {
		by := []model.AccountRef{site2, loader}[i%2]
		wg.Go(func() {
			for {
				w, ok, err := c.Claim(ctx, catalogue.Claim{Account: by, Subscription: jobs, At: now})
				if err == nil && ok {
					err = c.FinishWork(ctx, by, w.Item, nil, now)
				}
				if err != nil {
					t.Error(errors.Join(err))
				}
				if err != nil || !ok {
					return
				}
				mu.Lock()
				got[w.Message]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	for _, id := range ids {
		if got[id] != 1 {
			t.Errorf("message %s went to %d workers", id, got[id])
		}
	}
	if len(got) != n {
		t.Errorf("%d messages were claimed, want %d", len(got), n)
	}
	wantPending(t, c, jobs)
}
