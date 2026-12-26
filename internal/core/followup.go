package core

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// FollowUp is what somebody needs to know before asking a silent subscriber what
// has happened.
type FollowUp struct {
	Channel       catalogue.Channel
	Subscription  catalogue.Subscription
	UsualInterval time.Duration // between collections; zero if there is no telling
	Notes         []catalogue.Note
	Draft         string // a message to send
}

const (
	followUpNotes       = 100
	followUpCollections = 1000

	// oneVisit is how close together acknowledgements are when they belong to
	// the same visit by a client, which may collect many files each time.
	oneVisit = 5 * time.Minute
)

// FollowUp gathers what is known about a subscription.
func (s *Storage) FollowUp(ctx context.Context, ref model.SubscriptionRef) (f FollowUp, err error) {
	if f.Subscription, err = s.Catalogue.GetSubscription(ctx, ref); err != nil {
		return f, err
	}
	if !f.Subscription.Ended.IsZero() {
		return f, fmt.Errorf("%w: subscription %s", model.ErrEnded, ref)
	}
	if f.Channel, err = s.Catalogue.GetChannel(ctx, ref.ChannelRef); err != nil {
		return f, err
	}
	about := catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription}
	if f.Notes, err = s.Catalogue.ListNotes(ctx, about, "", followUpNotes); err != nil {
		return f, err
	}
	times, err := s.Catalogue.Collections(ctx, ref, followUpCollections)
	if err != nil {
		return f, err
	}
	f.UsualInterval = usualInterval(times)
	f.Draft = f.draft(s.Now())
	return f, nil
}

// usualInterval returns the median time between visits, or zero if there were
// not enough of them.
func usualInterval(times []time.Time) time.Duration {
	times = slices.SortedFunc(slices.Values(times), time.Time.Compare)
	var gaps []time.Duration
	for i := 1; i < len(times); i++ {
		if gap := times[i].Sub(times[i-1]); gap > oneVisit {
			gaps = append(gaps, gap)
		}
	}
	if len(gaps) < 3 {
		return 0
	}
	slices.Sort(gaps)
	return gaps[len(gaps)/2]
}

const dayFormat = "Monday 2 January 2006"

func (f FollowUp) draft(now time.Time) string {
	s := f.Subscription
	var b strings.Builder
	line := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if s.Courtesy {
		line("Subject: Does anyone still look at the files from %s?", f.Channel.ChannelRef)
		line("")
		line("Hello,")
		line("")
		line("Our records say that %s can look at files from %s, as %q. This is what we have:", oneLine(s.Team), f.Channel.ChannelRef, s.Subscription)
		line("")
		line("- What the files are: %s", oneLine(f.Channel.Purpose))
		line("- What you use them for: %s", oneLine(s.Purpose))
		line("- Set up: %s, by %s", s.Created.At.UTC().Format(dayFormat), s.Created.By)
		if seen := s.Activity.LastSeen(); seen.IsZero() {
			line("- Last looked: never")
		} else {
			line("- Last looked: %s", seen.UTC().Format(dayFormat))
		}
		line("")
		line("This is a courtesy: we do not keep any files for you, or tell you if they go. If something has come to depend on them, please say so, and we will arrange that.")
		line("")
		line("Otherwise, would you still like to have it?")
		line("")
		line("For reference, this is about the subscription %s.", s.SubscriptionRef)
		return b.String()
	}
	line("Subject: Does anyone still need the files from %s?", f.Channel.ChannelRef)
	line("")
	line("Hello,")
	line("")
	line("Our records say that %s collects files from %s, as %q. This is what we have:", oneLine(s.Team), f.Channel.ChannelRef, s.Subscription)
	line("")
	line("- What the files are: %s", oneLine(f.Channel.Purpose))
	line("- What you use them for: %s", oneLine(s.Purpose))
	if s.Depends != "" {
		line("- What depends on them: %s", oneLine(s.Depends))
	}
	line("- Set up: %s, by %s", s.Created.At.UTC().Format(dayFormat), s.Created.By)
	if a := s.Activity.Acknowledged; a.IsZero() {
		line("- Last collected: never")
	} else if u := f.UsualInterval; u != 0 {
		line("- Last collected: %s. Until then it was usually about every %s", a.UTC().Format(dayFormat), roughly(u))
	} else {
		line("- Last collected: %s", a.UTC().Format(dayFormat))
	}
	line("")
	switch n := s.Backlog.Messages; {
	case n > 0:
		line("%s waiting (%s), the oldest since %s.%s", files(n), size(s.Backlog.Bytes), s.WaitingSince().UTC().Format(dayFormat), safety(s, now))
	default:
		line("Nothing is waiting at the moment.")
	}
	if s.Activity.Misses > 0 {
		line("So far, %s been deleted before anyone collected %s, most recently on %s.", hasBeen(s.Activity.Misses), them(s.Activity.Misses), s.Activity.Missed.UTC().Format(dayFormat))
	}
	line("")
	line("Which of these is it?")
	line("")
	line("1. Something is broken, and you still need the files. When do you expect to have it working?")
	line("2. You no longer need them. Then we will stop keeping them for you.")
	line("3. We are asking the wrong people. Who should we ask?")
	line("")
	line("For reference, this is about the subscription %s.", s.SubscriptionRef)
	return b.String()
}

// safety says how long what is waiting will be there.
func safety(s catalogue.Subscription, now time.Time) string {
	first, deadline := s.FirstLoss(), s.Deadline()
	var out string
	switch {
	case first.IsZero():
	case !deadline.IsZero() && !deadline.After(first):
		return " Unless they are collected, we must start deleting them on " + deadline.UTC().Format(dayFormat) + "."
	case first.After(now):
		out = " We will keep them until " + first.UTC().Format(dayFormat) + ". After that, we start deleting them if we need the space."
	default:
		out = " We have kept them for as long as we promised, and will delete them when we need the space."
	}
	if !deadline.IsZero() {
		out += " In any case, we must start deleting them on " + deadline.UTC().Format(dayFormat) + "."
	}
	return out
}

func files(n int64) string {
	if n == 1 {
		return "1 file is"
	}
	return fmt.Sprintf("%d files are", n)
}

func hasBeen(n int64) string {
	if n == 1 {
		return "1 file has"
	}
	return fmt.Sprintf("%d files have", n)
}

func them(n int64) string {
	if n == 1 {
		return "it"
	}
	return "them"
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// roughly describes a duration as people would.
func roughly(d time.Duration) string {
	unit, n := "minutes", d.Round(time.Minute)/time.Minute
	switch {
	case d >= 47*time.Hour:
		unit, n = "days", d.Round(24*time.Hour)/(24*time.Hour)
	case d >= 23*time.Hour:
		return "day"
	case d >= 100*time.Minute:
		unit, n = "hours", d.Round(time.Hour)/time.Hour
	case d >= 50*time.Minute:
		return "hour"
	}
	return fmt.Sprintf("%d %s", n, unit)
}

// size describes a number of bytes as people would.
func size(n int64) string {
	units := []string{"bytes", "kB", "MB", "GB", "TB", "PB"}
	f, i := float64(n), 0
	for f >= 999.5 && i < len(units)-1 {
		f, i = f/1000, i+1
	}
	if i == 0 || f >= 99.5 {
		return fmt.Sprintf("%.0f %s", f, units[i])
	}
	return fmt.Sprintf("%.1f %s", f, units[i])
}

// NextReview is when to review something that was set up, or confirmed, today.
// It is zero if there are to be no reviews.
func (s *Storage) NextReview() time.Time {
	if s.Settings.ReviewMonths == 0 {
		return time.Time{}
	}
	return s.Now().UTC().Truncate(24*time.Hour).AddDate(0, s.Settings.ReviewMonths, 0)
}
