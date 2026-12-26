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
		return "publisher " + s.name()
	case s.Subscription != "":
		return "subscription " + s.name()
	}
	return "channel " + s.name()
}

func (s Subject) name() string {
	switch {
	case s.Publisher != "":
		return model.PublisherRef{ChannelRef: s.Channel, Publisher: s.Publisher}.String()
	case s.Subscription != "":
		return model.SubscriptionRef{ChannelRef: s.Channel, Subscription: s.Subscription}.String()
	}
	return s.Channel.String()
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

// Change is what somebody changed about a record.
type Change struct {
	Note  Note // for the record, unless it is a group or an account
	Event Event
}

// by returns nil if nothing that matters was different.
func (d differences) by(kind, group, subject string, by Created) *Change {
	if len(d) == 0 {
		return nil
	}
	var changes []any
	for _, x := range d {
		changes = append(changes, x)
	}
	return &Change{
		Note{At: by.At, Author: Automatic, Text: "Changed by " + by.By + ": " + strings.Join(d, "; ") + "."},
		audited(kind+".changed", group, subject, by, Data{"changes": changes}),
	}
}

// The Change methods describe the change from an older version of a record. They
// return nil if nothing that matters is different.

func (g Group) Change(old Group, by Created) *Change {
	var d differences
	d.add("title", old.Title, g.Title)
	d.add("team", old.Team, g.Team)
	d.add("contact", old.Contact, g.Contact)
	return d.by("group", g.Name, g.Name, by)
}

func (a Account) Change(old Account, by Created) *Change {
	var d differences
	d.add("title", old.Title, a.Title)
	d.add("kind", string(old.Kind), string(a.Kind))
	d.add("team", old.Team, a.Team)
	d.add("contact", old.Contact, a.Contact)
	d.add("staging quota", bytes(old.StagingQuota), bytes(a.StagingQuota))
	d.add("believed from", strings.Join(old.BelievedFrom, ", "), strings.Join(a.BelievedFrom, ", "))
	d.add("disabled", strconv.FormatBool(old.Disabled), strconv.FormatBool(a.Disabled))
	return d.by("account", a.Group, a.String(), by)
}

func bytes(n *int64) string {
	if n == nil {
		return ""
	}
	return strconv.FormatInt(*n, 10)
}

func (c Channel) Change(old Channel, by Created) *Change {
	var d differences
	d.about(old.About, c.About)
	d.add("content", old.Content, c.Content)
	d.add("minimum days", strconv.Itoa(old.MinDays), strconv.Itoa(c.MinDays))
	d.add("maximum days", whole(old.MaxDays), whole(c.MaxDays))
	d.add("alert after days", number(old.Retention.AlertAfterDays), number(c.Retention.AlertAfterDays))
	d.add("name pattern", old.Naming.Pattern, c.Naming.Pattern)
	d.add("name template", old.Naming.Template, c.Naming.Template)
	d.add("unique names", strconv.FormatBool(old.Naming.Unique), strconv.FormatBool(c.Naming.Unique))
	d.add("time zone of names", old.Naming.zone(), c.Naming.zone())
	d.add("open to subscribers", strconv.FormatBool(old.Open), strconv.FormatBool(c.Open))
	d.add("largest file in bytes", bytes(old.MaxFile), bytes(c.MaxFile))
	d.add("stage", string(old.Stage), string(c.Stage))
	d.add("notice", old.Notice, c.Notice)
	return d.by("channel", c.Group, c.String(), by)
}

func (p Publisher) Change(old Publisher, by Created) *Change {
	var d differences
	d.about(old.About, p.About)
	d.add("expected gap in hours", number(old.ExpectedGapHours), number(p.ExpectedGapHours))
	d.accounts(old.Accounts, p.Accounts)
	return d.by("publisher", p.Group, p.String(), by)
}

// CanFollow reports whether a subscription can be changed from old to s.
func (s Subscription) CanFollow(old Subscription) error {
	if s.Earlier != old.Earlier {
		return model.InvalidField("backlog", "whether a subscription has a backlog can only be chosen when it is created")
	}
	if s.Courtesy != old.Courtesy {
		return model.InvalidField("courtesy", "whether a subscription is a courtesy can only be chosen when it is created")
	}
	return nil
}

func (s Subscription) Change(old Subscription, by Created) *Change {
	var d differences
	d.about(old.About, s.About)
	d.add("what depends on it", old.Depends, s.Depends)
	d.add("queue", strconv.FormatBool(old.Queue), strconv.FormatBool(s.Queue))
	d.add("review date", date(old.ReviewBy), date(s.ReviewBy))
	d.accounts(old.Accounts, s.Accounts)
	return d.by("subscription", s.Group, s.String(), by)
}
