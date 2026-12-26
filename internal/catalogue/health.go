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

// MaxRetentionDays is the most that either limit can be. It keeps durations well within what a time.Duration can hold.
const MaxRetentionDays = 3650

// Retention is how long a channel keeps files. Between the two limits a file can
// be reclaimed: it stays for as long as there is room, and goes when its space is
// needed for something else.
type Retention struct {
	// MinDays is how long a file is safe, once it is published or, in a queue,
	// claimed or queued again.
	MinDays int

	// MaxDays is when a file must be gone, counting from when it was published,
	// whoever still wants it. Nil means that there is no such limit.
	MaxDays *int

	// AlertAfterDays is when a file that waits counts as late. Nil means half
	// of MinDays, which leaves time to do something about it. If that is 0, it
	// means half of MaxDays, or failing that, the same as by default.
	AlertAfterDays *float64
}

// DefaultRetention is for channels that do not say.
var DefaultRetention = Retention{MinDays: 14}

// Min is MinDays as a duration.
func (r Retention) Min() time.Duration { return time.Duration(r.MinDays) * day }

// Deadline is when a file must be gone, or zero if never.
func (r Retention) Deadline(published time.Time) time.Time {
	if r.MaxDays == nil || published.IsZero() {
		return time.Time{}
	}
	return published.Add(time.Duration(*r.MaxDays) * day)
}

// Due is when a file ought to go, which decides the order in which files make
// room for others. If nobody is owed it any longer, that is as soon as its
// guarantee is over; or else it is at its deadline, if there is one.
//
// It would be wrong to compare the days since then with the days left to some
// other file, however alike they look. One rises as time passes, and the other
// falls, so the longer a file had been of no use, the safer it would be.
func (r Retention) Due(published time.Time, owed bool) time.Time {
	if d := r.Deadline(published); owed && !d.IsZero() {
		return d
	}
	return published.Add(r.Min())
}

// AlertAfter is how long a file may wait before it is late.
func (r Retention) AlertAfter() time.Duration {
	switch {
	case r.AlertAfterDays != nil:
		return time.Duration(*r.AlertAfterDays * float64(day))
	case r.MinDays > 0:
		return r.Min() / 2
	case r.MaxDays != nil:
		return time.Duration(*r.MaxDays) * day / 2
	}
	return DefaultRetention.Min() / 2
}

func (r Retention) check() error {
	if r.MinDays < 0 || r.MinDays > MaxRetentionDays {
		return model.InvalidField("retention.min_days", "min_days must be from 0 to %d", MaxRetentionDays)
	}
	if r.MaxDays != nil && (*r.MaxDays < max(r.MinDays, 1) || *r.MaxDays > MaxRetentionDays) {
		return model.InvalidField("retention.max_days", "max_days must be at least 1, at least min_days, which is %d, and at most %d", r.MinDays, MaxRetentionDays)
	}
	// An alert is of no use after a file may have gone.
	most, what := MaxRetentionDays, "at most"
	if r.MinDays > 0 {
		most, what = r.MinDays, "at most min_days, which is"
	} else if r.MaxDays != nil {
		most, what = *r.MaxDays, "at most max_days, which is"
	}
	// Written so as to refuse NaN as well.
	if a := r.AlertAfterDays; a != nil && !(*a > 0 && *a <= float64(most)) {
		return model.InvalidField("retention.alert_after_days", "alert_after_days must be more than 0, and %s %d", what, most)
	}
	return nil
}

func checkGap(hours *float64) error {
	if hours != nil && !(*hours > 0 && *hours <= MaxRetentionDays*24) {
		return model.InvalidField("expected_gap_hours", "expected_gap_hours must be more than 0, and at most %d", MaxRetentionDays*24)
	}
	return nil
}

// Overdue reports whether a publisher has sent nothing for longer than expected.
// Nothing is expected of one that can no longer publish.
func (p Publisher) Overdue(now time.Time) bool {
	if p.ExpectedGapHours == nil || !p.Ended.IsZero() || !p.ChannelStage.Publishing() {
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
	case !s.Ended.IsZero():
		return Current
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
	return s.Backlog.Messages > 0 && now.Sub(s.WaitingSince()) > s.Retention.AlertAfter()
}

// WaitingSince is since when the oldest file has waited for this subscription. A
// file that is older than the subscription has not waited for longer than that. It
// is zero if none are waiting.
func (s Subscription) WaitingSince() time.Time {
	if t := s.Backlog.Oldest; t.IsZero() || t.After(s.Created.At) {
		return t
	}
	return s.Created.At
}

// Silenced reports whether alerts are to be held back. It does not change the
// subscription's health.
func (s Subscription) Silenced(now time.Time) bool { return s.SilencedUntil.After(now) }

// ReviewDue reports whether it is time to ask if anyone still needs this.
func (s Subscription) ReviewDue(now time.Time) bool {
	return s.Ended.IsZero() && !s.ReviewBy.IsZero() && !now.Before(s.ReviewBy)
}

// FirstLoss is when the next file can be lost, if nobody collects it. It is zero
// if none are waiting. Unless that is the file's deadline, it may be kept for
// longer.
func (s Subscription) FirstLoss() time.Time {
	var loss time.Time
	if !s.Backlog.Since.IsZero() {
		loss = s.Backlog.Since.Add(s.Retention.Min())
	}
	if d := s.Deadline(); loss.IsZero() || !d.IsZero() && d.Before(loss) {
		return d
	}
	return loss
}

// Deadline is when the next file will certainly be lost, if nobody collects it.
// It is zero if none are waiting, or the channel has no such limit.
func (s Subscription) Deadline() time.Time { return s.Retention.Deadline(s.Backlog.Oldest) }
