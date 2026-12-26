package core_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

var mover = catalogue.Created{At: time.UnixMilli(1_900_000_000_000), By: "it/boss"}

// busy fills the logs channel with some of everything. It returns the content of
// the two files that are still owed.
func busy(t *testing.T, s *core.Storage) (queued, waiting []byte) {
	t.Helper()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	c := s.Catalogue
	now := time.UnixMilli(1_800_000_000_123)
	s.Now = func() time.Time { now = now.Add(time.Second); return now }
	by := func() catalogue.Created { return catalogue.Created{At: s.Now(), By: "it/boss"} }
	why := func(text string) catalogue.Note { return catalogue.Note{At: s.Now(), Author: "it/boss", Text: text} }
	gap, alert, most, largest := 25.5, 0.5, 90, int64(1000)

	ch, err := c.GetChannel(ctx, logs)
	must(err)
	ch.About = catalogue.About{Title: "Lögs", Purpose: "Two\nlines", Team: "T", Contact: "C"}
	ch.Content, ch.MinDays, ch.MaxDays, ch.AlertAfterDays, ch.Notice = "CSV", 9, &most, &alert, "Moving"
	ch.Naming, ch.Open, ch.MaxFile = catalogue.Naming{Template: "{seq}_{name}", Unique: true, TimeZone: "Australia/Sydney"}, true, &largest
	must(c.UpdateChannel(ctx, ch, by()))
	jobs := model.SubscriptionRef{ChannelRef: logs, Subscription: "jobs"}
	must(c.CreateSubscription(ctx, catalogue.Subscription{SubscriptionRef: jobs, About: ch.About, Depends: "D", Queue: true, Earlier: true, Accounts: []model.AccountRef{reader, other}, ReviewBy: mover.At, Created: by()}))
	look := catalogue.Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: logs, Subscription: "look"}, About: ch.About, Earlier: true, Courtesy: true, Accounts: []model.AccountRef{other}, Created: by()}
	must(c.CreateSubscription(ctx, look))
	gone := model.SubscriptionRef{ChannelRef: logs, Subscription: "gone"}
	must(c.CreateSubscription(ctx, catalogue.Subscription{SubscriptionRef: gone, About: ch.About, Accounts: []model.AccountRef{other}, Created: by()}))
	extra := model.PublisherRef{ChannelRef: logs, Publisher: "extra"}
	must(c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: extra, About: ch.About, ExpectedGapHours: &gap, Accounts: []model.AccountRef{reader}, Created: by()}))
	_, _, err = s.NewSecret(ctx, reader, "a secret", "it/boss")
	must(err)
	must(c.CreateCredential(ctx, catalogue.Credential{Account: site, ID: "cert", Title: "by name", Certificate: &catalogue.Certificate{CA: "ca", Subject: "CN=x", Expires: now}, Created: by()}))
	must(c.CreateCredential(ctx, catalogue.Credential{Account: site, ID: "pin", Title: "pinned", Certificate: &catalogue.Certificate{Pinned: []byte("der"), KeyHash: [32]byte{1, 2}}, Created: by()}))

	send := func() ([]byte, string, model.Fingerprint) {
		data := contenttest.Data(100)
		fp := upload(t, s, site, data)
		return data, publishTo(t, s, fp, logs)[0].Message, fp
	}
	_, m1, fp1 := send() // collected by all
	_, _, err = s.Fetch(ctx, reader, archive(logs), m1)
	must(err)
	must(s.Acknowledge(ctx, reader, archive(logs), m1, fp1))
	w, _, _, err := claimWork(s, reader, jobs)
	must(err)
	must(s.Catalogue.FinishWork(ctx, reader, w.Item, nil, s.Now()))
	must(c.EndSubscription(ctx, other, gone, why("Over"))) // which cancels one
	_, m2, _ := send()                                     // withdrawn
	must(c.Withdraw(ctx, site, logs, m2, why("Oops")))
	queued, m3, fp3 := send() // claimed, but not finished
	must(s.Acknowledge(ctx, reader, archive(logs), m3, fp3))
	_, _, _, err = claimWork(s, other, jobs)
	must(err)
	waiting, m4, _ := send() // fetched and not acknowledged
	_, f, err := s.Fetch(ctx, reader, archive(logs), m4)
	must(err)
	f.Close()
	must(c.EndPublisher(ctx, extra, why("Over")))
	must(c.Silence(ctx, archive(logs), mover.At, why("Because")))
	for _, about := range []catalogue.Subject{{Channel: logs}, {Channel: logs, Publisher: "p"}, {Channel: logs, Subscription: "archive"}} {
		_, err := c.AddNote(ctx, about, why("Note on "+about.String()))
		must(err)
	}
	must(s.RecordSeen(ctx))
	return queued, waiting
}

// Being believed without proof does the work of a credential. A channel that is
// moved without credentials must not leave its accounts open elsewhere.
func TestBeliefMovesOnlyWithCredentials(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		a, err := s.Catalogue.GetAccount(ctx, site)
		if err == nil {
			a.BelievedFrom = []string{"10.1.2.3"}
			err = s.Catalogue.UpdateAccount(ctx, a, mover)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, credentials := range []bool{true, false} {
			to := empty(t, s)
			if _, err := to.Catalogue.RestoreChannel(ctx, dump(t, s, logs, core.NoMessages, credentials), logs, mover, false); err != nil {
				t.Fatal(err)
			}
			if a, err := to.Catalogue.GetAccount(ctx, site); err != nil || len(a.BelievedFrom) == 1 != credentials {
				t.Errorf("with credentials: %v, it arrived as %+v, %v", credentials, a, err)
			}
		}
	})
}

func claimWork(s *core.Storage, by model.AccountRef, sub model.SubscriptionRef) (catalogue.Work, bool, string, error) {
	w, ok, err := s.Claim(ctx, by, sub, "w", 0, nil)
	if err == nil && !ok {
		err = errors.New("there was nothing to claim")
	}
	return w, ok, w.Message, err
}

func dump(t *testing.T, s *core.Storage, ref model.ChannelRef, which core.Which, credentials bool) catalogue.ChannelDump {
	t.Helper()
	d, err := s.DumpChannel(ctx, ref, which, credentials, "it/boss")
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(d) // as if it had travelled
	if err != nil {
		t.Fatal(err)
	}
	var out catalogue.ChannelDump
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// empty makes a server with nothing in it, of the same sort as another.
func empty(t *testing.T, like *core.Storage) *core.Storage {
	var out *core.Storage
	sameKind := reflect.TypeOf(like.Catalogue)
	for _, open := range kinds {
		files, cat := open(t)
		if reflect.TypeOf(cat) == sameKind {
			out = &core.Storage{Content: files, Catalogue: cat, Settings: like.Settings, Now: func() time.Time { return mover.At }}
		}
	}
	return out
}

func TestMoveChannel(t *testing.T) {
	each(t, func(t *testing.T, from *core.Storage) {
		queued, waiting := busy(t, from)
		d := dump(t, from, logs, core.AllMessages, true)
		if len(d.Messages) != 4 || len(d.Credentials) != 3 || len(d.Accounts) != 3 || len(d.Publishers) != 2 || len(d.Subscriptions) != 4 {
			t.Errorf("the dump has %d messages, %d credentials, %d accounts, %d publishers and %d subscriptions", len(d.Messages), len(d.Credentials), len(d.Accounts), len(d.Publishers), len(d.Subscriptions))
		}
		if i := slices.IndexFunc(d.Subscriptions, func(s catalogue.DumpedRelation) bool { return s.Name == "jobs" }); !d.Subscriptions[i].Earlier {
			t.Error("the dump does not say that a subscription began with a backlog")
		}
		if i := slices.IndexFunc(d.Subscriptions, func(s catalogue.DumpedRelation) bool { return s.Name == "look" }); !d.Subscriptions[i].Courtesy {
			t.Error("the dump does not say that a subscription is a courtesy")
		}
		to := empty(t, from)

		rehearsal, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, true)
		if err != nil || rehearsal.Owed != 2 || len(rehearsal.Missing) != 2 || rehearsal.Messages != 4 || len(rehearsal.Accounts) != 3 || len(rehearsal.Existing) != 0 || !slices.Equal(rehearsal.Groups, []string{"isp"}) {
			t.Errorf("a rehearsal gives %+v, %v", rehearsal, err)
		}
		if gs, err := to.Catalogue.ListGroups(ctx, catalogue.Page{Limit: 9}); len(gs) != 0 || err != nil {
			t.Errorf("a rehearsal left %v, %v", gs, err)
		}
		if _, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, false); err != nil {
			t.Fatal(err)
		}
		if _, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, false); !errors.Is(err, model.ErrExists) {
			t.Errorf("restoring it twice: %v", err)
		}

		// Everything arrived: a dump of the copy is the same, but for the note
		// that says how it got there.
		d2 := dump(t, to, logs, core.AllMessages, true)
		i := slices.IndexFunc(d2.Notes, func(n catalogue.DumpedNote) bool {
			return strings.HasPrefix(n.Text, "Restored by it/boss from a dump of isp/logs")
		})
		if i < 0 {
			t.Fatalf("there is no note about the restoration: %+v", d2.Notes)
		}
		d2.Notes = slices.Delete(d2.Notes, i, i+1)
		d2.Made = d.Made
		a, _ := json.MarshalIndent(d, "", " ")
		b, _ := json.MarshalIndent(d2, "", " ")
		if !bytes.Equal(a, b) {
			la, lb := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
			for i := range la {
				if i >= len(lb) || la[i] != lb[i] {
					t.Fatalf("the copy differs at line %d:\n%s\nwant\n%s", i, strings.Join(lb[max(0, i-6):min(len(lb), i+3)], "\n"), strings.Join(la[max(0, i-6):i+3], "\n"))
				}
			}
		}

		// Whoever restored it is answerable for all of it, and not whoever set it
		// up on the other server.
		es, err := to.Catalogue.Events(ctx, catalogue.EventQuery{Limit: 100})
		if err != nil || len(es) != 1+3+3+1 { // group, accounts, credentials, channel
			t.Errorf("%d events, %v: %+v", len(es), err, es)
		}
		for _, e := range es {
			if e.Actor != "it/boss" || !e.At.Equal(mover.At) {
				t.Errorf("an event by %s at %s: %+v", e.Actor, e.At, e)
			}
		}

		// The same secret and certificates work.
		ks, err := from.Catalogue.ListCredentials(ctx, reader)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := to.Catalogue.Authenticate(ctx, reader, ks[0].Hash); err != nil {
			t.Errorf("the old secret does not work: %v", err)
		}

		// What is owed is still owed, but not here yet.
		ps, err := to.Pending(ctx, reader, archive(logs), "", 9, 0, nil)
		if err != nil || len(ps) != 1 {
			t.Fatalf("Pending = %v, %v", ps, err)
		}
		// Whoever only looks sees no more than that, because nothing else comes along.
		look := model.SubscriptionRef{ChannelRef: logs, Subscription: "look"}
		if before, err := from.Pending(ctx, other, look, "", 9, 0, nil); err != nil || len(before) != 3 {
			t.Errorf("before it moved, one could look at %v, %v", before, err)
		}
		if after, err := to.Pending(ctx, other, look, "", 9, 0, nil); err != nil || len(after) != 2 {
			t.Errorf("after it moved, one can look at %v, %v", after, err)
		}
		if _, _, err := to.Fetch(ctx, reader, archive(logs), ps[0].Message); !errors.Is(err, model.ErrDamaged) {
			t.Errorf("fetching what is not here: %v", err)
		}
		if err := to.Supply(ctx, reader, logs, ps[0].Message, bytes.NewReader(queued)); !errors.Is(err, model.ErrMismatch) {
			t.Errorf("supplying the wrong file: %v", err)
		}
		if err := to.Supply(ctx, reader, logs, ps[0].Message, bytes.NewReader(waiting[:50])); !errors.Is(err, content.ErrIncomplete) {
			t.Errorf("supplying part of the file: %v", err)
		}
		_, f, err := from.Read(ctx, reader, logs, ps[0].Message)
		if err != nil {
			t.Fatal(err)
		}
		if err := to.Supply(ctx, reader, logs, ps[0].Message, f); err != nil {
			t.Errorf("supplying it: %v", err)
		}
		f.Close()
		if err := to.Supply(ctx, reader, logs, ps[0].Message, bytes.NewReader(waiting)); !errors.Is(err, model.ErrExists) {
			t.Errorf("supplying it again: %v", err)
		}
		_, f, err = to.Fetch(ctx, reader, archive(logs), ps[0].Message)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := io.ReadAll(f); err != nil || !bytes.Equal(got, waiting) {
			t.Errorf("it arrived as %d bytes, %v", len(got), err)
		}
		f.Close()
		// The other can come from its publisher, who need not know any of this.
		upload(t, to, site, queued)
		w, _, _, err := claimWork(to, other, model.SubscriptionRef{ChannelRef: logs, Subscription: "jobs"})
		if err != nil {
			t.Fatal(err)
		}
		if _, f, err := to.FetchWork(ctx, other, w.Item); err != nil {
			t.Errorf("fetching the work: %v", err)
		} else {
			f.Close()
		}
	})
}

func TestMoveIntoCompany(t *testing.T) {
	each(t, func(t *testing.T, from *core.Storage) {
		busy(t, from)
		to := empty(t, from)
		if err := setUp(to.Catalogue); err != nil {
			t.Fatal(err)
		}
		d := dump(t, from, logs, core.OwedMessages, true)
		if len(d.Messages) != 2 {
			t.Errorf("%d messages are owed, want 2", len(d.Messages))
		}
		as := model.ChannelRef{Group: "isp", Channel: "logs2"}
		if _, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, false); !errors.Is(err, model.ErrExists) {
			t.Errorf("onto a channel that is there: %v", err)
		}
		if _, err := to.Catalogue.RestoreChannel(ctx, d, model.ChannelRef{Group: "nowhere", Channel: "logs"}, mover, false); !errors.Is(err, model.ErrNotFound) {
			t.Errorf("into a group that is not there: %v", err)
		}
		r, err := to.Catalogue.RestoreChannel(ctx, d, as, mover, false)
		if err != nil || len(r.Existing) != 3 || len(r.Accounts) != 0 || len(r.Groups) != 0 || r.Owed != 2 {
			t.Errorf("RestoreChannel = %+v, %v", r, err)
		}
		// Accounts that are there are not given anybody else's credentials.
		for _, a := range []model.AccountRef{site, reader} {
			if ks, err := to.Catalogue.ListCredentials(ctx, a); len(ks) != 0 || err != nil {
				t.Errorf("%s now has %d credentials, %v", a, len(ks), err)
			}
		}
		if ps, err := to.Pending(ctx, reader, archive(as), "", 9, 0, nil); len(ps) != 1 || err != nil {
			t.Errorf("Pending = %v, %v", ps, err)
		}

		// Records alone can be copied, even on the same server.
		n := dump(t, from, logs, core.NoMessages, false)
		if len(n.Messages)+len(n.Credentials) != 0 {
			t.Errorf("there are %d messages and %d credentials", len(n.Messages), len(n.Credentials))
		}
		if _, err := from.Catalogue.RestoreChannel(ctx, d, as, mover, false); !errors.Is(err, model.ErrExists) {
			t.Errorf("messages that are there already: %v", err)
		}
		if _, err := from.Catalogue.RestoreChannel(ctx, n, as, mover, false); err != nil {
			t.Errorf("records alone: %v", err)
		}
	})
}

// A dump may have been edited, or worse.
func TestBadDumps(t *testing.T) {
	each(t, func(t *testing.T, from *core.Storage) {
		busy(t, from)
		good := dump(t, from, logs, core.AllMessages, true)
		to := empty(t, from)
		for what, spoil := range map[string]func(*catalogue.ChannelDump){
			"another format":        func(d *catalogue.ChannelDump) { d.Format = 2 },
			"nothing":               func(d *catalogue.ChannelDump) { *d = catalogue.ChannelDump{} },
			"a bad stage":           func(d *catalogue.ChannelDump) { d.Record.Stage = "x" },
			"no retention":          func(d *catalogue.ChannelDump) { d.Record.MinDays = -1 },
			"an unknown account":    func(d *catalogue.ChannelDump) { d.Publishers[0].Accounts[0] = "isp/x" },
			"an account twice":      func(d *catalogue.ChannelDump) { d.Accounts[1] = d.Accounts[0] },
			"an account's bad name": func(d *catalogue.ChannelDump) { d.Accounts[0].Account = "isp/../x" },
			"no group":              func(d *catalogue.ChannelDump) { d.Groups = nil },
			"a bad template":        func(d *catalogue.ChannelDump) { d.Record.Naming.Template = "/{name}" },
			"a short hash":          func(d *catalogue.ChannelDump) { d.Credentials[0].Hash = []byte("x") },
			"a certificate without its hash": func(d *catalogue.ChannelDump) {
				i := slices.IndexFunc(d.Credentials, func(c catalogue.DumpedCredential) bool { return c.KeyHash != nil })
				d.Credentials[i].KeyHash = nil
			},
			"an empty credential": func(d *catalogue.ChannelDump) {
				d.Credentials[0].Hash, d.Credentials[0].KeyHash = nil, nil
				d.Credentials[0].CA = ""
			},
			"a publisher twice":        func(d *catalogue.ChannelDump) { d.Publishers[1].Name = d.Publishers[0].Name },
			"a subscription twice":     func(d *catalogue.ChannelDump) { d.Subscriptions[1].Name = d.Subscriptions[0].Name },
			"a subscription's name":    func(d *catalogue.ChannelDump) { d.Subscriptions[0].Name = "a/b" },
			"a note on nothing":        func(d *catalogue.ChannelDump) { d.Notes[0].Subscription = "x" },
			"a bad fingerprint":        func(d *catalogue.ChannelDump) { d.Messages[0].Fingerprint = "md5-x-1" },
			"a message's bad ID":       func(d *catalogue.ChannelDump) { d.Messages[0].ID = "a/b" },
			"a message twice":          func(d *catalogue.ChannelDump) { d.Messages[1].ID = d.Messages[0].ID },
			"a file's bad name":        func(d *catalogue.ChannelDump) { d.Messages[0].Name = "../../etc/passwd" },
			"an unknown publisher":     func(d *catalogue.ChannelDump) { d.Messages[0].Publisher = "x" },
			"an unknown uploader":      func(d *catalogue.ChannelDump) { d.Messages[0].Account = "isp/x" },
			"a delivery to nothing":    func(d *catalogue.ChannelDump) { d.Messages[0].Deliveries[0].Subscription = "x" },
			"a delivery to a courtesy": func(d *catalogue.ChannelDump) { d.Messages[0].Deliveries[0].Subscription = "look" },
			"a courtesy and a queue": func(d *catalogue.ChannelDump) {
				d.Subscriptions[slices.IndexFunc(d.Subscriptions, func(s catalogue.DumpedRelation) bool { return s.Courtesy })].Queue = true
			},
			"a delivery's bad state": func(d *catalogue.ChannelDump) { d.Messages[3].Deliveries[0].State = "claimed" },
			"settled at no time":     func(d *catalogue.ChannelDump) { d.Messages[0].Deliveries[0].Settled = time.Time{} },
			"owed to what has ended": func(d *catalogue.ChannelDump) {
				i := slices.IndexFunc(d.Subscriptions, func(s catalogue.DumpedRelation) bool { return s.Name == "archive" })
				d.Subscriptions[i].Ended = mover.At
			},
			"owed on an archive":  func(d *catalogue.ChannelDump) { d.Record.Stage = catalogue.Archived },
			"withdrawn, but owed": func(d *catalogue.ChannelDump) { d.Messages[3].Withdrawn = mover.At },
		} {
			b, _ := json.Marshal(good)
			var d catalogue.ChannelDump
			if err := json.Unmarshal(b, &d); err != nil {
				t.Fatal(err)
			}
			spoil(&d)
			if r, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, false); !errors.Is(err, model.ErrInvalid) {
				t.Errorf("%s: %+v, %v; want ErrInvalid", what, r, err)
			}
		}
		if gs, err := to.Catalogue.ListGroups(ctx, catalogue.Page{Limit: 9}); len(gs) != 0 || err != nil {
			t.Errorf("they left %v, %v", gs, err)
		}
	})
}

func TestReconcile(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		here := publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs)[0].Message
		lost := publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs)[0].Message
		p, f, err := s.Fetch(ctx, reader, archive(logs), lost)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		if err := s.Content.Delete(ctx, p.Content); err != nil {
			t.Fatal(err)
		}
		if present, missing, err := s.Reconcile(ctx); present != 1 || missing != 1 || err != nil {
			t.Errorf("Reconcile = %d, %d, %v", present, missing, err)
		}
		if _, _, err := s.Fetch(ctx, reader, archive(logs), lost); !errors.Is(err, model.ErrDamaged) {
			t.Errorf("fetching what is missing: %v", err)
		}
		if _, f, err := s.Fetch(ctx, reader, archive(logs), here); err != nil {
			t.Errorf("fetching what is here: %v", err)
		} else {
			f.Close()
		}
		for range 2 { // both are to be checked at once, though neither is old
			if wait, err := s.CheckContent(ctx, 1000*time.Hour); wait != 0 || err != nil {
				t.Errorf("CheckContent = %s, %v", wait, err)
			}
		}
		if wait, err := s.CheckContent(ctx, 1000*time.Hour); wait == 0 || err != nil {
			t.Errorf("a third time, CheckContent = %s, %v", wait, err)
		}
		if err := s.Catalogue.RecheckDamaged(ctx); err != nil {
			t.Fatal(err)
		}
		if k, at, _, err := s.Catalogue.LeastChecked(ctx); k != p.Content || at.UnixMilli() != 0 || err != nil {
			t.Errorf("next to be checked is %s, last at %s, %v", k, at, err)
		}
	})
}

// A file that is here but damaged has to be supplied just as one that is not.
func TestRestoreOverDamage(t *testing.T) {
	each(t, func(t *testing.T, from *core.Storage) {
		data := contenttest.Data(100)
		id := publishTo(t, from, upload(t, from, site, data), logs)[0].Message
		d := dump(t, from, logs, core.OwedMessages, false)
		to := empty(t, from)
		if _, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, false); err != nil {
			t.Fatal(err)
		}
		// The same content again, in another message.
		again := d
		again.Messages = append([]catalogue.DumpedMessage{}, d.Messages...)
		again.Messages[0].ID = "06hapkrmtr9bkhbf9meyhhz17m"
		again.Messages = append(again.Messages, again.Messages[0])
		again.Messages[1].ID = "06hapkrmvttm1svh73jc4kwcv8"
		copied := model.ChannelRef{Group: logs.Group, Channel: "copy"}
		got, err := to.Catalogue.RestoreChannel(ctx, again, copied, mover, false)
		if err != nil || got.Owed != 2 || len(got.Missing) != 1 {
			t.Fatalf("got %+v, %v; want 2 owed and 1 missing", got, err)
		}
		// One copy serves all of them.
		if err := to.Supply(ctx, site, logs, id, bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
		for _, x := range []struct {
			ref model.ChannelRef
			id  string
		}{{logs, id}, {copied, again.Messages[0].ID}, {copied, again.Messages[1].ID}} {
			_, f, err := to.Fetch(ctx, reader, archive(x.ref), x.id)
			if err != nil {
				t.Errorf("%s %s: %v", x.ref, x.id, err)
				continue
			}
			f.Close()
		}
	})
}

// meddling ends a subscription while its channel is being dumped.
type meddling struct {
	catalogue.Catalogue
	t     *testing.T
	times int
}

func (m *meddling) ListSubscriptions(ctx context.Context, ref model.ChannelRef, p catalogue.Page) ([]catalogue.Subscription, error) {
	if m.times--; m.times == 0 {
		if err := m.EndSubscription(ctx, reader, archive(ref), catalogue.Note{At: time.Now(), Author: "it/boss", Text: "x"}); err != nil {
			m.t.Error(err)
		}
	}
	return m.Catalogue.ListSubscriptions(ctx, ref, p)
}

func TestDumpWhileThingsEnd(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs)
		to := empty(t, s)
		s.Catalogue = &meddling{s.Catalogue, t, 1}
		d := dump(t, s, logs, core.AllMessages, false)
		if len(d.Messages) != 1 || d.Subscriptions[0].Ended.IsZero() {
			t.Errorf("the dump is %+v", d)
		}
		if _, err := to.Catalogue.RestoreChannel(ctx, d, logs, mover, false); err != nil {
			t.Error(err)
		}
	})
}

func TestSupply(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		data := contenttest.Data(100)
		id := publishTo(t, s, upload(t, s, site, data), logs)[0].Message
		m, err := s.Catalogue.GetMessage(ctx, logs, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CanSupply(ctx, logs, id); !errors.Is(err, model.ErrExists) {
			t.Errorf("nothing is wrong with it, but CanSupply = %v", err)
		}
		if _, err := s.Catalogue.Supply(ctx, content.NewKey(m.Fingerprint), time.Now()); !errors.Is(err, model.ErrExists) {
			t.Errorf("nothing is wrong with it, but Supply = %v", err)
		}
		if _, err := s.Catalogue.Supply(ctx, content.NewKey(contenttest.Fingerprint([]byte("x"))), time.Now()); !errors.Is(err, model.ErrNotFound) {
			t.Errorf("nobody needs it, but Supply = %v", err)
		}

		// It is there, but somebody found something wrong with it.
		if _, err := s.Catalogue.Checked(ctx, m.Content, time.Now(), false); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Read(ctx, reader, logs, id); !errors.Is(err, model.ErrDamaged) {
			t.Errorf("Read = %v, want ErrDamaged", err)
		}
		files := s.Content
		s.Content = &small{Store: files, other: 1000}
		if _, err := s.CanSupply(ctx, logs, id); !errors.Is(err, content.ErrNoSpace) {
			t.Errorf("the disk is full, but CanSupply = %v", err)
		}
		s.Content = files
		if err := s.Supply(ctx, reader, logs, id, bytes.NewReader(data)); err != nil {
			t.Error(err)
		}
		if n := countFiles(t, s); n != 1 {
			t.Errorf("%d files are held, want only the good one", n)
		}

		// A server that was restored forgets what used to be wrong, because its
		// files are not the same ones.
		if m, err = s.Catalogue.GetMessage(ctx, logs, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Catalogue.Checked(ctx, m.Content, time.Now(), false); err != nil {
			t.Fatal(err)
		}
		if present, missing, err := s.Reconcile(ctx); present != 1 || missing != 0 || err != nil {
			t.Errorf("Reconcile = %d, %d, %v", present, missing, err)
		}
		if _, f, err := s.Read(ctx, reader, logs, id); err != nil {
			t.Errorf("after Reconcile, Read = %v", err)
		} else {
			f.Close()
		}
	})
}

// hasty finds the damage just before somebody else does.
type hasty struct{ catalogue.Catalogue }

func (h hasty) Checked(ctx context.Context, k content.Key, at time.Time, sound bool) (bool, error) {
	if _, err := h.Catalogue.Checked(ctx, k, at, sound); err != nil {
		return false, err
	}
	return h.Catalogue.Checked(ctx, k, at, sound)
}

func TestDamageIsReportedOnce(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		id := publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs)[0].Message
		m, err := s.Catalogue.GetMessage(ctx, logs, id)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Content.Delete(ctx, m.Content); err != nil {
			t.Fatal(err)
		}
		s.Catalogue = hasty{s.Catalogue}
		s.Damaged = func(_ content.Key, fault error) { t.Errorf("reported again: %v", fault) }
		if _, _, err := s.Fetch(ctx, reader, archive(logs), id); !errors.Is(err, model.ErrDamaged) {
			t.Errorf("Fetch = %v, want ErrDamaged", err)
		}
	})
}
