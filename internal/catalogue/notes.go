package catalogue

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

// Subject is what a note is about: a channel, or if Publisher or Subscription
// is not empty, that part of it.
type Subject struct {
	Channel      model.ChannelRef
	Publisher    string
	Subscription string
}

func (s Subject) String() string {
	switch {
	case s.Publisher != "":
		return "publisher " + model.PublisherRef{ChannelRef: s.Channel, Publisher: s.Publisher}.String()
	case s.Subscription != "":
		return "subscription " + model.SubscriptionRef{ChannelRef: s.Channel, Subscription: s.Subscription}.String()
	}
	return "channel " + s.Channel.String()
}

// Note is a comment on a record. Notes are never changed or deleted, so that the
// history can be trusted.
type Note struct {
	ID     string
	At     time.Time
	Author string // an account, or Automatic
	Text   string
}

// Automatic is the author of notes that Panama adds. It cannot be mistaken for
// an account, whose name always has a slash.
const Automatic = "panama"

// MaxNote is the longest note, in bytes.
const MaxNote = 10000

// Check reports whether a note is acceptable.
func (n Note) Check() error {
	if strings.TrimSpace(n.Text) == "" {
		return model.InvalidField("text", "a note must say something")
	}
	if len(n.Text) > MaxNote {
		return model.InvalidField("text", "a note can have at most %d bytes", MaxNote)
	}
	return nil
}

// differences describes a change to a record, for a note.
type differences []string

func (d *differences) add(field, old, new string) {
	if old != new {
		*d = append(*d, fmt.Sprintf("%s was %s", field, quote(old)))
	}
}

// quote shows what a field used to be. The new value is in the record itself.
func quote(s string) string {
	if s == "" {
		return "empty"
	}
	const most = 1000
	if r := []rune(s); len(r) > most {
		return strconv.Quote(string(r[:most])) + " (and more)"
	}
	return strconv.Quote(s)
}

func (d *differences) about(old, new About) {
	d.add("title", old.Title, new.Title)
	d.add("purpose", old.Purpose, new.Purpose)
	d.add("team", old.Team, new.Team)
	d.add("contact", old.Contact, new.Contact)
}

func (d *differences) accounts(old, new []model.AccountRef) {
	for _, a := range old {
		if !slices.Contains(new, a) {
			*d = append(*d, "account "+a.String()+" was removed")
		}
	}
	for _, a := range new {
		if !slices.Contains(old, a) {
			*d = append(*d, "account "+a.String()+" was added")
		}
	}
}

func number(f *float64) string {
	if f == nil {
		return ""
	}
	return strconv.FormatFloat(*f, 'g', -1, 64)
}

func whole(n *int) string {
	if n == nil {
		return ""
	}
	return strconv.Itoa(*n)
}

func date(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.DateOnly)
}

// note returns an automatic note about a change, and whether there was one.
func (d differences) note(by Created) (Note, bool) {
	return Note{At: by.At, Author: Automatic, Text: "Changed by " + by.By + ": " + strings.Join(d, "; ") + "."}, len(d) > 0
}

// The Change methods describe the change from an older version of a record. They
// return false if nothing that matters is different.

func (c Channel) Change(old Channel, by Created) (Note, bool) {
	var d differences
	d.about(old.About, c.About)
	d.add("content", old.Content, c.Content)
	d.add("minimum days", strconv.Itoa(old.MinDays), strconv.Itoa(c.MinDays))
	d.add("maximum days", whole(old.MaxDays), whole(c.MaxDays))
	d.add("alert after days", number(old.Retention.AlertAfterDays), number(c.Retention.AlertAfterDays))
	d.add("stage", string(old.Stage), string(c.Stage))
	d.add("notice", old.Notice, c.Notice)
	d.add("early release", strconv.FormatBool(old.Retention.EarlyRelease), strconv.FormatBool(c.Retention.EarlyRelease))
	return d.note(by)
}

func (p Publisher) Change(old Publisher, by Created) (Note, bool) {
	var d differences
	d.about(old.About, p.About)
	d.add("expected gap in hours", number(old.ExpectedGapHours), number(p.ExpectedGapHours))
	d.accounts(old.Accounts, p.Accounts)
	return d.note(by)
}

func (s Subscription) Change(old Subscription, by Created) (Note, bool) {
	var d differences
	d.about(old.About, s.About)
	d.add("what depends on it", old.Depends, s.Depends)
	d.add("queue", strconv.FormatBool(old.Queue), strconv.FormatBool(s.Queue))
	d.add("review date", date(old.ReviewBy), date(s.ReviewBy))
	d.accounts(old.Accounts, s.Accounts)
	return d.note(by)
}
