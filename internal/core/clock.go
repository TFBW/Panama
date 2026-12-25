package core

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// A clock that is wrong can do damage. If it leaps ahead by a month, files that
// people are waiting for seem to have reached their deadlines. A server that was
// off for a month sees the same thing, and there it is true. Nobody can tell the
// two apart from inside, so Panama does not try.
//
// It keeps track of the trusted time instead: what the time ought to be, going by
// when it last knew, and how long it has been running since. If the clock is far
// from that, it says so, and deletes things only when both agree that it is time
// to. That goes on until somebody accepts the clock, the clock is put right, or
// nobody has done either for long enough. It cannot go on for ever, because some
// files must go.
type clock struct {
	mu     sync.Mutex
	known  bool
	state  catalogue.Clock
	ran    time.Duration // what Running said when state was worked out
	jumped time.Duration // how far ahead the clock was, or if negative, behind
}

var started = time.Now()

// running returns how long the process has been running, whatever happens to the
// clock.
func (s *Storage) running() time.Duration {
	if s.Running != nil {
		return s.Running()
	}
	return time.Since(started)
}

// TrustedNow is the time to go by when deleting things.
func (s *Storage) TrustedNow() time.Time {
	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()
	now := s.Now().Round(0)
	if !s.clock.known {
		return now
	}
	expected := s.clock.state.Trusted.Add(s.running() - s.clock.ran)
	// It may have jumped since WatchClock last looked.
	if now.After(expected) && (!s.clock.state.Detected.IsZero() || s.far(now.Sub(expected))) {
		return expected
	}
	return now
}

// far reports whether a disagreement is too large to be ordinary.
func (s *Storage) far(d time.Duration) bool {
	return s.Settings.ClockJump > 0 && d.Abs() >= s.Settings.ClockJump
}

// WatchClock compares the clock with the trusted time. Call it when starting,
// before anything else, and every minute or so.
func (s *Storage) WatchClock(ctx context.Context) error {
	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()
	now, ran := s.Now().Round(0), s.running()
	state, passed := s.clock.state, ran-s.clock.ran
	if !s.clock.known {
		var err error
		if state, err = s.Catalogue.Clock(ctx); err != nil {
			return err
		}
		if state.Trusted.IsZero() {
			state.Trusted = now // a new server has nothing else to go by
		}
		passed = 0 // or longer, but who can say?
	}
	expected := state.Trusted.Add(passed)
	jump := now.Sub(expected)
	var event *catalogue.Event
	say := func(e catalogue.Event) { event = &e }
	switch {
	case !s.far(jump):
		if !state.Detected.IsZero() {
			say(catalogue.ClockRightEvent(now))
		}
		state, jump = catalogue.Clock{Trusted: now}, 0
	case state.Detected.IsZero():
		state = catalogue.Clock{Trusted: expected, Detected: now}
		say(catalogue.ClockJumpEvent(jump, now))
	default:
		state.Trusted = expected
		state.Waited += passed
		if s.Settings.ClockWait > 0 && state.Waited >= s.Settings.ClockWait {
			say(catalogue.ClockAcceptedEvent(jump, catalogue.By(now)))
			state, jump = catalogue.Clock{Trusted: now}, 0
		}
	}
	return s.setClock(ctx, state, ran, jump, event)
}

// setClock records the state of the clock, and what happened to it, if anything
// did.
func (s *Storage) setClock(ctx context.Context, state catalogue.Clock, ran, jump time.Duration, event *catalogue.Event) error {
	if event != nil {
		if err := s.Catalogue.Record(ctx, *event); err != nil {
			return err
		}
		if s.ClockEvent != nil {
			s.ClockEvent(*event)
		}
	}
	if err := s.Catalogue.SetClock(ctx, state); err != nil {
		return err
	}
	s.clock.known, s.clock.state, s.clock.ran, s.clock.jumped = true, state, ran, jump
	return nil
}

// ClockState says what is going on with the clock.
type ClockState struct {
	Now, Trusted time.Time
	Jump         time.Duration // zero if all is well
	Detected     time.Time     // zero if all is well
	Accepts      time.Duration // until the clock is accepted without anybody saying so; zero if never
}

// Clock returns the state of the clock.
func (s *Storage) Clock() ClockState {
	trusted := s.TrustedNow()
	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()
	out := ClockState{Now: s.Now(), Trusted: trusted, Jump: s.clock.jumped, Detected: s.clock.state.Detected}
	if !out.Detected.IsZero() && s.Settings.ClockWait > 0 {
		out.Accepts = max(time.Second, s.Settings.ClockWait-s.clock.state.Waited)
	}
	return out
}

// AcceptClock takes the clock's word for it. It fails with model.ErrEnded if
// there is nothing wrong.
func (s *Storage) AcceptClock(ctx context.Context, by string) error {
	s.clock.mu.Lock()
	defer s.clock.mu.Unlock()
	if s.clock.state.Detected.IsZero() {
		return fmt.Errorf("%w: the clock agrees with what is known about the time", model.ErrEnded)
	}
	now := s.Now().Round(0)
	e := catalogue.ClockAcceptedEvent(s.clock.jumped, catalogue.Created{At: now, By: by})
	return s.setClock(ctx, catalogue.Clock{Trusted: now}, s.running(), 0, &e)
}
