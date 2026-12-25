package catalogue

import (
	"math"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

// This file is about noticing silence: what counts as late, overdue or lost.
// All of it is worked out from facts in the records whenever somebody asks, so
// it cannot be out of date.

const day = 24 * time.Hour

// MaxRetentionDays keeps durations well within what a time.Duration can hold.
const MaxRetentionDays = 3650

// Retention is how long a channel keeps files.
type Retention struct {
	// Days is how long to keep a file, whether or not everybody has it.
	Days int

	// AlertAfterDays is when a file that waits counts as late. Nil means half
	// of Days, which leaves time to do something about it.
	AlertAfterDays *float64

	// EarlyRelease lets go of a file once every subscription has it.
	EarlyRelease bool
}

// DefaultRetention is for channels that do not say.
var DefaultRetention = Retention{Days: 14, EarlyRelease: true}

// Keep is Days as a duration.
func (r Retention) Keep() time.Duration { return time.Duration(r.Days) * day }

// AlertAfter is how long a file may wait before it is late.
func (r Retention) AlertAfter() time.Duration {
	if r.AlertAfterDays == nil {
		return r.Keep() / 2
	}
	return time.Duration(*r.AlertAfterDays * float64(day))
}

func (r Retention) check() error {
	if r.Days < 1 || r.Days > MaxRetentionDays {
		return model.InvalidField("retention.days", "files must be kept for 1 to %d days", MaxRetentionDays)
	}
	// Written so as to refuse NaN as well.
	if a := r.AlertAfterDays; a != nil && !(*a > 0 && *a <= float64(r.Days)) {
		return model.InvalidField("retention.alert_after_days", "it must be more than 0, and at most the %d days for which files are kept", r.Days)
	}
	return nil
}

func checkGap(hours *float64) error {
	if hours != nil && !(*hours > 0 && *hours <= MaxRetentionDays*24) {
		return model.InvalidField("expected_gap_hours", "it must be more than 0, and at most %d", MaxRetentionDays*24)
	}
	return nil
}

// Overdue reports whether a publisher has sent nothing for longer than expected.
func (p Publisher) Overdue(now time.Time) bool {
	if p.ExpectedGapHours == nil {
		return false
	}
	last := p.LastPublished
	if last.IsZero() {
		last = p.Created.At
	}
	return now.Sub(last) > time.Duration(math.Round(*p.ExpectedGapHours*float64(time.Hour)))
}

// LastSeen is when a subscriber last asked for anything. Seen alone can be out of
// date, because it is recorded a little later than the rest, or lost in a crash.
func (a Activity) LastSeen() time.Time {
	last := a.Seen
	for _, t := range []time.Time{a.Fetched, a.Acknowledged} {
		if t.After(last) {
			last = t
		}
	}
	return last
}

// Health is how well a subscription is being collected.
type Health string

const (
	Current     Health = "current"
	Late        Health = "late"         // something has waited too long
	MissingData Health = "missing_data" // something was deleted before anyone collected it
)

// Health says how a subscription is doing. Data counts as missing until
// something is acknowledged after it was lost, which shows that somebody is
// there again.
func (s Subscription) Health(now time.Time) Health {
	switch {
	case s.Activity.Missed.After(s.Activity.Acknowledged):
		return MissingData
	case s.Late(now):
		return Late
	}
	return Current
}

// Late reports whether something has waited too long. That can be true at the
// same time as data is missing.
func (s Subscription) Late(now time.Time) bool {
	return s.Backlog.Messages > 0 && now.Sub(s.Backlog.Oldest) > s.Retention.AlertAfter()
}

// Silenced reports whether alerts are to be held back. It does not change the
// subscription's health.
func (s Subscription) Silenced(now time.Time) bool { return s.SilencedUntil.After(now) }

// ReviewDue reports whether it is time to ask if anyone still needs this.
func (s Subscription) ReviewDue(now time.Time) bool {
	return !s.ReviewBy.IsZero() && !now.Before(s.ReviewBy)
}

// FirstLoss is when the next file will be deleted, if nobody collects it. It is
// zero if none are waiting.
func (s Subscription) FirstLoss() time.Time {
	if s.Backlog.Since.IsZero() {
		return time.Time{}
	}
	return s.Backlog.Since.Add(s.Retention.Keep())
}
