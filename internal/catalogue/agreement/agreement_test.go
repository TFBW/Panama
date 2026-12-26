// Package agreement checks that the two catalogues agree. Each passes the same
// tests, but only for situations that somebody thought of.
package agreement

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/memory"
	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/model"
)

var ctx = context.Background()

// side is one of the catalogues. Each makes up its own IDs for messages and work,
// so these are known by when they appeared.
type side struct {
	catalogue.Catalogue
	messages, work []string
	keys           map[model.Fingerprint][]content.Key // that it was ever given
}

// hide replaces IDs with numbers.
func (s *side) hide(text string) string {
	for i, id := range s.messages {
		text = strings.ReplaceAll(text, id, fmt.Sprintf("message-%d", i))
	}
	for i, id := range s.work {
		text = strings.ReplaceAll(text, id, fmt.Sprintf("item-%d", i))
	}
	return text
}

type world struct {
	*rand.Rand
	*testing.T
	now      time.Time
	files    []model.Fingerprint
	channels []model.ChannelRef
	subs     []model.SubscriptionRef
	pubs     []model.PublisherRef
	accounts []model.AccountRef
	model    *side // to see what makes sense to do
	messages int   // on each side
	work     int
}

func pick[T any](w *world, xs []T) T { return xs[w.IntN(len(xs))] }

func (w *world) note() catalogue.Note {
	return catalogue.Note{At: w.now, Author: "g/boss", Text: "Because"}
}

// kinds of failure that must be the same on both sides.
func failure(err error) string {
	for _, e := range []error{model.ErrInvalid, model.ErrNotFound, model.ErrExists, model.ErrMismatch, model.ErrNotPublisher, model.ErrNotSubscriber, model.ErrAmbiguousPublisher,
		model.ErrPublishedDifferently, model.ErrNotQueue, model.ErrClaimFirst, model.ErrStale, model.ErrSettled, model.ErrClosed, model.ErrEnded, model.ErrDamaged} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	return fmt.Sprint(err)
}

func removed(s *side, r catalogue.Removed) string {
	var fps []string
	for _, k := range r.Files {
		fp, _ := k.Fingerprint()
		fps = append(fps, fp.String())
	}
	slices.Sort(fps)
	return fmt.Sprint(r.Missed, r.Bytes, fps)
}

// step chooses something to do, and returns what does it to one side and
// describes the result.
func (w *world) step() (string, func(*side) string) {
	at, fp, ch, sub, by := w.now, pick(w, w.files), pick(w, w.channels), pick(w, w.subs), pick(w, w.accounts)
	n, item := -1, -1
	if w.messages > 0 {
		n = w.messages - 1 - w.IntN(min(w.messages, 12))
	}
	if w.work > 0 {
		item = w.work - 1 - w.IntN(min(w.work, 6))
	}
	// Mostly choose something that makes sense.
	x := w.IntN(200)
	if w.IntN(8) > 0 {
		switch {
		case x >= 36 && x < 75:
			if fs, _ := w.model.Staged(ctx, by); len(fs) > 0 {
				fp = pick(w, fs).Fingerprint
			}
		case x >= 75 && x < 106:
			if by == w.accounts[0] {
				by = w.accounts[1]
			}
			if ps, _ := w.model.Pending(ctx, by, sub, "", 10); len(ps) > 0 {
				n = slices.Index(w.model.messages, pick(w, ps).Message)
			}
		case x >= 125 && x < 139:
			if is, _ := w.model.Work(ctx, by, 10); len(is) > 0 {
				item = slices.Index(w.model.work, pick(w, is).Item)
			}
		}
	}
	message := func(s *side) string {
		if n < 0 {
			return "none"
		}
		return s.messages[n]
	}
	workItem := func(s *side) string {
		if item < 0 {
			return "none"
		}
		return s.work[item]
	}
	request := catalogue.StageRequest{Account: by, Fingerprint: fp, At: at, Expires: at.Add(5 * 24 * time.Hour)}
	switch {
	case x < 30:
		return "stage", func(s *side) string {
			k := content.NewKey(fp)
			surplus, err := s.Stage(ctx, request, k)
			s.keys[fp] = append(s.keys[fp], k)
			return fmt.Sprint(surplus == "", surplus == k, failure(err))
		}
	case x < 36:
		short := catalogue.Shortcut(w.IntN(3))
		return "stage held", func(s *side) string {
			ok, err := s.StageHeld(ctx, request, short)
			return fmt.Sprint(ok, failure(err))
		}
	case x < 75:
		r := catalogue.PublishRequest{Account: by, Fingerprint: fp, At: at, RememberUntil: at.Add(3 * 24 * time.Hour), Targets: []catalogue.Target{{Channel: ch}}}
		if other := pick(w, w.channels); other != ch {
			r.Targets = append(r.Targets, catalogue.Target{Channel: other})
		}
		if w.IntN(4) == 0 {
			r.Name = pick(w, []string{"a", "b", "C"})
		}
		if w.IntN(5) == 0 {
			return "preview", func(s *side) string {
				name, err := s.Preview(ctx, by, r.Targets[0], cmp.Or(r.Name, "d"), at)
				return fmt.Sprint(name, failure(err))
			}
		}
		return "publish", func(s *side) string {
			p, err := s.Publish(ctx, r)
			if err == nil && !p.Repeated {
				for _, m := range p.Messages {
					s.messages = append(s.messages, m.Message)
				}
			}
			return fmt.Sprint(p, failure(err))
		}
	case x < 100:
		return "acknowledge", func(s *side) string {
			var fp model.Fingerprint
			if n >= 0 {
				if m, err := s.GetMessage(ctx, sub.ChannelRef, message(s)); err == nil {
					fp = m.Fingerprint
				}
			}
			return failure(s.Acknowledge(ctx, by, sub, message(s), fp, at))
		}
	case x < 106:
		return "fetch", func(s *side) string {
			p, err := s.Fetch(ctx, by, sub, message(s), at)
			p.Content = ""
			return fmt.Sprint(p, failure(err))
		}
	case x < 125:
		return "claim", func(s *side) string {
			i, ok, err := s.Claim(ctx, catalogue.Claim{Account: by, Subscription: sub, At: at})
			if ok {
				s.work = append(s.work, i.Item)
			}
			i.Content = ""
			return fmt.Sprint(i, ok, failure(err))
		}
	case x < 135:
		return "finish", func(s *side) string { return failure(s.FinishWork(ctx, by, workItem(s), nil, at)) }
	case x < 139:
		return "fetch work", func(s *side) string {
			i, err := s.FetchWork(ctx, by, workItem(s), at)
			i.Content = ""
			return fmt.Sprint(i, failure(err))
		}
	case x < 145:
		return "requeue", func(s *side) string { return failure(s.Requeue(ctx, by, sub, message(s), at)) }
	case x < 150:
		return "unstage", func(s *side) string { return failure(s.Unstage(ctx, by, fp)) }
	case x < 162:
		return "shred", func(s *side) string {
			r, next, err := s.Shred(ctx, at)
			return fmt.Sprint(removed(s, r), next.UnixMilli(), failure(err))
		}
	case x < 176:
		bytes := int64(w.IntN(600))
		return fmt.Sprintf("reclaim %d", bytes), func(s *side) string {
			r, ok, err := s.Reclaim(ctx, at, bytes)
			return fmt.Sprint(removed(s, r), ok, failure(err))
		}
	case x < 178:
		return "announce", func(s *side) string {
			n, err := s.Announce(ctx, at)
			return fmt.Sprint(n, failure(err))
		}
	case x < 180:
		return "garbage", func(s *side) string {
			ks, err := s.TakeGarbage(ctx, 1000)
			return fmt.Sprint(removed(s, catalogue.Removed{Files: ks}), failure(err))
		}
	case x < 182:
		return "expire staging", func(s *side) string {
			out, err := s.ExpireStaging(ctx, at)
			return fmt.Sprint(out, failure(err))
		}
	case x < 184:
		before, limit := at.Add(-time.Duration(w.IntN(20*24))*time.Hour), w.IntN(20)
		return "prune", func(s *side) string {
			n, err := s.Prune(ctx, before, limit)
			return fmt.Sprint(n, failure(err))
		}
	case x < 188:
		sound := w.IntN(2) == 0
		return "check", func(s *side) string {
			any := false
			for _, k := range s.keys[fp] { // of which at most one is still there
				ok, err := s.Checked(ctx, k, at, sound)
				if err != nil {
					return failure(err)
				}
				any = any || ok
			}
			return fmt.Sprint(any, "<nil>")
		}
	case x < 192:
		return "withdraw", func(s *side) string { return failure(s.Withdraw(ctx, by, ch, message(s), w.note())) }
	case x < 193 && w.IntN(8) == 0:
		return "end subscription", func(s *side) string { return failure(s.EndSubscription(ctx, by, sub, w.note())) }
	case x < 194 && w.IntN(8) == 0:
		p := pick(w, w.pubs)
		return "end publisher", func(s *side) string { return failure(s.EndPublisher(ctx, p, w.note())) }
	case x < 195 && len(w.subs) < 16:
		n := catalogue.Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: ch, Subscription: fmt.Sprint("new-", len(w.subs))}, About: catalogue.About{Purpose: "P", Team: "T"},
			Queue: w.IntN(2) == 0, Earlier: w.IntN(3) > 0, Courtesy: w.IntN(3) == 0, Accounts: w.accounts[1:], Created: catalogue.Created{At: at, By: "g/boss"}}
		return "subscribe", func(s *side) string {
			err := s.CreateSubscription(ctx, n)
			if err == nil && s == w.model {
				w.subs = append(w.subs, n.SubscriptionRef)
			}
			return failure(err)
		}
	default:
		r := catalogue.Retention{MinDays: w.IntN(7)}
		if w.IntN(2) == 0 {
			most := max(r.MinDays, 1) + w.IntN(8)
			r.MaxDays = &most
		}
		stage := catalogue.Active
		if w.IntN(6) == 0 {
			stage = pick(w, []catalogue.Stage{catalogue.Deprecated, catalogue.Closed, catalogue.Archived})
		}
		var names catalogue.Naming
		var largest *int64
		if w.IntN(3) == 0 {
			names = catalogue.Naming{Pattern: pick(w, []string{"", "[a-z].*"}), Template: pick(w, []string{"", "{seq}", "{name}-{date}", "{publisher}{time}"}), Unique: w.IntN(2) == 0}
		}
		if w.IntN(6) == 0 {
			n := int64(1 + w.IntN(200))
			largest = &n
		}
		return "change channel", func(s *side) string {
			c, err := s.GetChannel(ctx, ch)
			if err != nil {
				return failure(err)
			}
			c.Retention, c.Stage, c.Naming, c.MaxFile = r, stage, names, largest
			return failure(s.UpdateChannel(ctx, c, catalogue.Created{At: at, By: "g/boss"}))
		}
	}
}

// describe returns everything that can be seen from outside.
func (w *world) describe(s *side) string {
	var b strings.Builder
	st, err := s.Statistics(ctx, "", w.now)
	fmt.Fprintln(&b, st.HeldBytes, st.Reclaimable, st.ReclaimableAtLoss, st.Damaged, st.Staging, failure(err))
	for _, ch := range w.channels {
		c, err := s.GetChannel(ctx, ch)
		fmt.Fprintln(&b, ch, c.Stage, c.Version, c.Readers, c.Withdrawals, c.Published, failure(err))
		ms, err := s.ListMessages(ctx, ch, "", 1000)
		for _, m := range ms {
			m.Content = "" // which is different
			fmt.Fprintln(&b, " ", m)
		}
		ns, err2 := s.ListNotes(ctx, catalogue.Subject{Channel: ch}, "", 5)
		fmt.Fprintln(&b, ns, failure(err), failure(err2))
	}
	es, err := s.Events(ctx, catalogue.EventQuery{Newest: true, Limit: 20})
	fmt.Fprintln(&b, es, failure(err))
	for _, r := range w.subs {
		x, err := s.GetSubscription(ctx, r)
		fmt.Fprintf(&b, "%v %v %v %v %+v %+v %v %v %v %v\n", r, x.Earlier, x.Courtesy, x.WaitingSince(), x.Backlog, x.Activity, x.Ended, x.Health(w.now), x.FirstLoss(), failure(err))
		// What it can collect, by number, because IDs differ. Then what comes after one.
		var after string
		for range 2 {
			ps, err := s.Pending(ctx, w.accounts[1], r, after, 25)
			for _, p := range ps {
				fmt.Fprint(&b, slices.Index(s.messages, p.Message), p.Name, " ")
			}
			fmt.Fprintln(&b, failure(err))
			if len(ps) > 0 {
				after = ps[len(ps)/2].Message
			}
		}
		ts, err := s.Collections(ctx, r, 10)
		fmt.Fprintln(&b, ts, failure(err))
	}
	for _, p := range w.pubs {
		x, err := s.GetPublisher(ctx, p)
		fmt.Fprintln(&b, p, x.Messages, x.Bytes, x.LastPublished, x.Ended, x.ChannelStage, failure(err))
	}
	for _, a := range w.accounts {
		staged, err := s.Staged(ctx, a)
		items, err2 := s.Work(ctx, a, 1000)
		for i := range items {
			items[i].Content = ""
		}
		fmt.Fprintln(&b, a, staged, items, failure(err), failure(err2))
	}
	return s.hide(b.String())
}

func run(t *testing.T, seed uint64, steps int) {
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "panama.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sides := []*side{{Catalogue: memory.New(), keys: map[model.Fingerprint][]content.Key{}}, {Catalogue: db, keys: map[model.Fingerprint][]content.Key{}}}
	w := &world{Rand: rand.New(rand.NewPCG(seed, 0)), T: t, model: sides[0], now: time.UnixMilli(1_767_225_600_000)}
	for range 8 {
		w.files = append(w.files, contenttest.Fingerprint(contenttest.Data(50+w.IntN(100))))
	}
	gap := 20.0
	about, made := catalogue.About{Purpose: "P", Team: "T"}, catalogue.Created{At: w.now, By: "test"}
	for _, a := range []string{"boss", "one", "two"} {
		w.accounts = append(w.accounts, model.AccountRef{Group: "g", Account: a})
	}
	for _, c := range []string{"a", "b", "c"} {
		ch := model.ChannelRef{Group: "g", Channel: c}
		w.channels = append(w.channels, ch)
		w.pubs = append(w.pubs, model.PublisherRef{ChannelRef: ch, Publisher: "p"}, model.PublisherRef{ChannelRef: ch, Publisher: "q"})
		if c != "c" { // which nobody collects from
			w.subs = append(w.subs, model.SubscriptionRef{ChannelRef: ch, Subscription: "all"}, model.SubscriptionRef{ChannelRef: ch, Subscription: "queue"})
		}
	}
	for _, s := range sides {
		errs := []error{s.CreateGroup(ctx, catalogue.Group{Name: "g", Created: made})}
		for _, a := range w.accounts {
			errs = append(errs, s.CreateAccount(ctx, catalogue.Account{AccountRef: a, Kind: catalogue.System, Created: made}))
		}
		errs = append(errs, s.MakeAdministrator(ctx, w.accounts[0], made))
		for _, ch := range w.channels {
			errs = append(errs, s.CreateChannel(ctx, catalogue.Channel{ChannelRef: ch, About: about, Retention: catalogue.Retention{MinDays: 2}, Created: made}))
		}
		for i, p := range w.pubs {
			errs = append(errs, s.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: p, About: about, ExpectedGapHours: &gap, Accounts: []model.AccountRef{w.accounts[i%2]}, Created: made}))
		}
		for _, x := range w.subs {
			errs = append(errs, s.CreateSubscription(ctx, catalogue.Subscription{SubscriptionRef: x, About: about, Queue: x.Subscription == "queue", Accounts: w.accounts[1:], Created: made}))
		}
		if err := errors.Join(errs...); err != nil {
			t.Fatal(err)
		}
	}
	var story []string
	counts := map[string]int{}
	for i := range steps {
		w.now = w.now.Add(time.Duration(w.IntN(int(2 * time.Hour))))
		what, do := w.step()
		a, b := sides[0].hide(do(sides[0])), sides[1].hide(do(sides[1]))
		a, b = sides[0].hide(a), sides[1].hide(b) // now that any new IDs are known
		story = append(story, fmt.Sprintf("%s %s: %s", w.now.Format("02 15:04"), what, a))
		if strings.HasSuffix(a, "<nil>") {
			counts[strings.Fields(what)[0]]++
		}
		if len(sides[0].messages) != len(sides[1].messages) || len(sides[0].work) != len(sides[1].work) || a != b {
			t.Fatalf("seed %d, step %d, %s:\n%s\n%s\nafter\n%s", seed, i, what, a, b, strings.Join(story[max(0, len(story)-15):], "\n"))
		}
		w.messages, w.work = len(sides[0].messages), len(sides[0].work)
		if a, b := w.describe(sides[0]), w.describe(sides[1]); a != b {
			la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
			for j := range la {
				if j >= len(lb) || la[j] != lb[j] {
					t.Fatalf("seed %d, step %d, after %s:\nmemory: %s\nsqlite: %s\nafter\n%s", seed, i, what, la[j], lb[min(j, len(lb)-1)], strings.Join(story[max(0, len(story)-15):], "\n"))
				}
			}
		}
	}
	t.Log(seed, counts)
}

// Set AGREEMENT to try more, and starting from another place.
func TestAgreement(t *testing.T) {
	first, seeds, steps := 0, 4, 400
	if testing.Short() {
		seeds, steps = 3, 200
	}
	if s := os.Getenv("AGREEMENT"); s != "" {
		if _, err := fmt.Sscanf(s, "%d+%d", &first, &seeds); err != nil {
			t.Fatal("AGREEMENT should be like 1000+200")
		}
	}
	for seed := first; seed < first+seeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { t.Parallel(); run(t, uint64(seed), steps) })
	}
}
