package core_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

const hour = time.Hour

// watch is a machine with a clock that can be wrong.
type watch struct {
	*testing.T
	s         *core.Storage
	wall      time.Time
	ran       time.Duration
	happened  []string
	delivered int
}

func newWatch(t *testing.T, s *core.Storage) *watch {
	w := &watch{T: t, s: s, wall: time.Now().Truncate(time.Millisecond)}
	w.boot()
	return w
}

// boot starts the server again, with only what it recorded to go by.
func (w *watch) boot() {
	w.Helper()
	old := w.s
	w.s = &core.Storage{Content: old.Content, Catalogue: old.Catalogue, Settings: old.Settings,
		Now: func() time.Time { return w.wall }, Running: func() time.Duration { return w.ran },
		ClockEvent: func(e catalogue.Event) { w.happened = append(w.happened, e.Type) }}
	w.look()
}

func (w *watch) look() {
	w.Helper()
	if err := w.s.WatchClock(ctx); err != nil {
		w.Fatal(err)
	}
}

// run lets time pass, looking every hour.
func (w *watch) run(d time.Duration) {
	w.Helper()
	for ; d > 0; d -= hour {
		w.wall, w.ran = w.wall.Add(min(d, hour)), w.ran+min(d, hour)
		w.look()
	}
}

func (w *watch) want(what string, jump, lag time.Duration, events ...string) {
	w.Helper()
	c := w.s.Clock()
	if c.Jump != jump || c.Detected.IsZero() != (jump == 0) {
		w.Errorf("%s: the jump is %s, want %s", what, c.Jump, jump)
	}
	if got := w.wall.Sub(w.s.TrustedNow()); got != lag {
		w.Errorf("%s: the trusted time is %s behind, want %s", what, got, lag)
	}
	if got := strings.Join(w.happened, " "); got != strings.Join(events, " ") {
		w.Errorf("%s: %q happened, want %q", what, got, events)
	}
	w.happened = nil
}

func TestClock(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		w := newWatch(t, s)
		w.want("new", 0, 0)
		w.run(100 * hour)
		w.want("after some time", 0, 0)
		w.wall = w.wall.Add(23 * hour)
		w.look()
		w.want("a small jump", 0, 0)
		if err := w.s.AcceptClock(ctx, "it/boss"); !errors.Is(err, model.ErrEnded) {
			t.Errorf("accepting it when nothing is wrong: %v", err)
		}

		// It leaps ahead, and is put right.
		w.wall = w.wall.Add(1000 * hour)
		if lag := w.wall.Sub(w.s.TrustedNow()); lag != 1000*hour {
			t.Errorf("before anybody looked, the trusted time is %s behind", lag)
		}
		w.look()
		w.want("a leap", 1000*hour, 1000*hour, "clock.jumped")
		w.run(10 * hour)
		w.want("a while later", 1000*hour, 1000*hour)
		w.wall = w.wall.Add(-1000 * hour)
		w.look()
		w.want("put right", 0, 0, "clock.right")

		// It leaps ahead, and nobody does anything. Restarting does not help.
		w.wall = w.wall.Add(1000 * hour)
		w.run(41 * hour)
		w.want("again", 1000*hour, 1000*hour, "clock.jumped")
		w.boot()
		w.want("after a restart", 1000*hour, 1000*hour)
		w.run(31 * hour)
		w.want("nearly", 1000*hour, 1000*hour)
		w.run(hour)
		w.want("after 72 hours", 0, 0, "clock.accepted")

		// It was off for a week, and somebody says so.
		w.wall = w.wall.Add(168 * hour)
		w.boot()
		w.want("after a week", 168*hour, 168*hour, "clock.jumped")
		if c := w.s.Clock(); c.Accepts != 72*hour {
			t.Errorf("it would be accepted in %s", c.Accepts)
		}
		if err := w.s.AcceptClock(ctx, "it/boss"); err != nil {
			t.Fatal(err)
		}
		w.want("accepted", 0, 0, "clock.accepted")
		es, err := w.s.Catalogue.Events(ctx, catalogue.EventQuery{Newest: true, Audited: true, Limit: 1})
		if err != nil || es[0].Actor != "it/boss" || es[0].Data.Text() != `{"seconds":604800}` {
			t.Errorf("the audit log has %+v, %v", es, err)
		}
		w.boot()
		w.want("after another restart", 0, 0)

		// It goes back in time. Then the clock itself is the safe one to use.
		w.wall = w.wall.Add(-500 * hour)
		w.look()
		w.want("backwards", -500*hour, 0, "clock.jumped")
		w.s.Settings.ClockWait = 0
		w.run(500 * hour)
		w.want("with no limit to the wait", -500*hour, 0)

		w.s.Settings.ClockJump = 0
		w.look()
		w.want("turned off", 0, 0, "clock.right")
		w.wall = w.wall.Add(9999 * hour)
		w.look()
		w.want("turned off", 0, 0)
	})
}

// What it is all for: a jump must not destroy anything.
func TestClockProtectsFiles(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		s.Settings.StagingLife = 7 * 24 * hour
		disk := &small{Store: s.Content}
		s.Content = disk
		w := newWatch(t, s)
		setMaximum(t, s.Catalogue, 20)
		publishTo(t, w.s, upload(t, w.s, site, contenttest.Data(400)), logs)
		upload(t, w.s, site, contenttest.Data(400)) // staged

		w.wall = w.wall.Add(1000 * hour)
		w.look()
		if got, err := w.s.Tidy(ctx); err != nil || got.Shredded+got.Unneeded+got.Orphans+len(got.Unpublished) != 0 {
			t.Errorf("after a leap, Tidy = %+v, %v", got, err)
		}
		if _, err := w.s.Accept(ctx, site, contenttest.Fingerprint(contenttest.Data(300)), ""); err == nil {
			t.Error("after a leap, room was made by deleting what is guaranteed")
		}
		if n := countFiles(t, w.s); n != 2 {
			t.Fatalf("%d files are left, want 2", n)
		}
		w.run(72 * hour) // it wasn't the clock after all
		got, err := w.s.Tidy(ctx)
		if err != nil || got.Shredded != 1 || got.Missed[archive(logs)] != 1 || got.Unneeded != 1 {
			t.Errorf("once it is accepted, Tidy = %+v, %v", got, err)
		}
	})
}
