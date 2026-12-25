package catalogue

import (
	"fmt"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// This file is about how things come to an end. Records do not go away when
// they do, because what used to be there is part of the story.

// Stage is how far a channel has come towards its end.
type Stage string

const (
	Active     Stage = "active"
	Deprecated Stage = "deprecated" // works as before, with a warning to its users
	Closed     Stage = "closed"     // nothing more can be published
	Archived   Stage = "archived"   // nor can anything be collected
)

// Publishing reports whether files can still be published.
func (s Stage) Publishing() bool { return s != Closed && s != Archived }

// Collecting reports whether files can still be collected.
func (s Stage) Collecting() bool { return s != Archived }

// Refusal is the error for something that a channel's stage does not allow. It
// includes the notice, because whoever is turned away needs that the most.
func (s Stage) Refusal(ref model.ChannelRef, notice string) error {
	if notice != "" {
		notice = ". " + notice
	}
	return fmt.Errorf("%w: channel %s is %s%s", model.ErrClosed, ref, s, notice)
}

func (s Stage) check() error {
	switch s {
	case Active, Deprecated, Closed, Archived:
		return nil
	}
	return model.InvalidField("stage", "stage must be active, deprecated, closed or archived, and not %q", s)
}

// MaxNotice is the longest notice that a channel can have, in bytes. It has to
// fit in a header.
const MaxNotice = 500

func checkNotice(s string) error {
	if len(s) > MaxNotice {
		return model.InvalidField("notice", "a notice can have at most %d bytes", MaxNotice)
	}
	if strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) {
		return model.InvalidField("notice", "a notice must be a single line")
	}
	return nil
}

// Message is a message, past or present, and what became of it.
type Message struct {
	ID          string
	Fingerprint model.Fingerprint
	Name        string
	Description string
	Publisher   string
	By          model.AccountRef // the account that published it
	Published   time.Time
	Uploaded    bool        // by the publisher, who otherwise only quoted the fingerprint
	Kept        bool        // whether its content was not given up
	Damaged     bool        // whether it is damaged, or missing
	Content     content.Key // if Kept
	Withdrawal  Withdrawal
	Deliveries  []Delivery // in order of subscription
}

// Withdrawal is when a message was withdrawn, by whom, and why. It is zero if it
// was not.
type Withdrawal struct {
	At         time.Time
	By, Reason string
}

// State is how a delivery stands.
type State string

const (
	Waiting      State = "pending"
	Claimed      State = "claimed"
	Acknowledged State = "acknowledged"
	Missed       State = "missed"    // the content went before it was collected
	Cancelled    State = "cancelled" // the message was withdrawn, or the subscription ended
)

// Delivery is what became of a message at one subscription.
type Delivery struct {
	Subscription string
	State        State
	First, Last  time.Time // when it was fetched; zero if never
	Settled      time.Time // zero while it is waiting or claimed
}

// because makes a note about an ending.
func because(what string, why Note) (Note, error) {
	if strings.TrimSpace(why.Text) == "" {
		return why, model.InvalidField("reason", "say why")
	}
	if why.Text = fmt.Sprintf("%s: %s", what, why.Text); len(why.Text) > MaxNote {
		return why, model.InvalidField("reason", "the reason is too long")
	}
	return why, nil
}

// EndingNote is the note to add when a publisher or subscription ends.
func EndingNote(why Note) (Note, error) { return because("Ended", why) }

// WithdrawalNote is the note to add to a channel when a message is withdrawn.
func WithdrawalNote(id, name string, why Note) (Note, error) {
	return because(fmt.Sprintf("Withdrew %s (message %s)", name, id), why)
}
