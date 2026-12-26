package catalogue

import (
	"encoding/json"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Event is something that happened. Together they are the feed that other
// programs follow. Those that somebody is answerable for are the audit log.
//
// The methods of Catalogue that change something record it themselves, as part of
// the same change, so that neither can happen without the other.
type Event struct {
	ID      string // in order of time
	At      time.Time
	Type    string
	Group   string // whose managers may see it; empty if it is about the server
	Subject string // the full name of what it is about
	Actor   string // an account, or Automatic
	Audited bool
	Data    Data // details, which depend on the type
}

// Data can be put into JSON and back without changing.
type Data map[string]any

// Text is the data as JSON.
func (d Data) Text() string {
	if len(d) == 0 {
		return "{}"
	}
	b, err := json.Marshal(d)
	if err != nil {
		panic(err) // there is nothing in it that could fail
	}
	return string(b)
}

// EventQuery asks for part of the log.
type EventQuery struct {
	Group   string // only what is about this group; empty for everything
	Audited bool   // only the audit log
	Newest  bool   // newest first, and before After; or else oldest first, and after it
	After   string // an ID; empty for all
	Limit   int
}

// Latest, as EventQuery.After, means after everything there is so far.
const Latest = "latest"

// By is the Created of an automatic change.
func By(at time.Time) Created { return Created{At: at, By: Automatic} }

func audited(kind, group, subject string, by Created, data Data) Event {
	return Event{At: by.At, Type: kind, Group: group, Subject: subject, Actor: by.By, Audited: true, Data: data}
}

func happened(kind, group, subject string, by Created, data Data) Event {
	e := audited(kind, group, subject, by, data)
	e.Audited = false
	return e
}

// These describe the events that the catalogue records.

func (g Group) Creation() Event { return audited("group.created", g.Name, g.Name, g.Created, nil) }

func (a Account) Creation() Event {
	return audited("account.created", a.Group, a.String(), a.Created, Data{"kind": string(a.Kind)})
}

func (c Channel) Creation() Event {
	return audited("channel.created", c.Group, c.String(), c.Created, nil)
}

func (p Publisher) Creation() Event {
	return audited("publisher.created", p.Group, p.String(), p.Created, Data{"accounts": names(p.Accounts)})
}

// Creation is for when a subscription begins. Its Backlog must be right if it is
// owed what the channel had already.
func (s Subscription) Creation() Event {
	d := Data{"accounts": names(s.Accounts)}
	if s.Courtesy {
		d["courtesy"] = true
	} else if s.Earlier {
		d["backlog"] = s.Backlog.Messages
	}
	return audited("subscription.created", s.Group, s.String(), s.Created, d)
}

func (c Credential) Creation() Event {
	return audited("credential.created", c.Account.Group, c.Account.String(), c.Created, c.data())
}

// Revocation is for when a credential is deleted.
func (c Credential) Revocation(by Created) Event {
	return audited("credential.revoked", c.Account.Group, c.Account.String(), by, c.data())
}

func (c Credential) data() Data {
	kind := "secret"
	if c.Certificate != nil {
		kind = "certificate"
	}
	return Data{"credential": c.ID, "type": kind, "title": c.Title}
}

func names(as []model.AccountRef) []any {
	out := []any{}
	for _, a := range as {
		out = append(out, a.String())
	}
	return out
}

// AdministratorEvent is for when an account becomes an administrator, or no
// longer is.
func AdministratorEvent(a model.AccountRef, added bool, by Created) Event {
	kind := "administrator.removed"
	if added {
		kind = "administrator.added"
	}
	return audited(kind, "", a.String(), by, nil)
}

func (g Grant) event(kind string, by Created) Event {
	return audited(kind, g.Group, g.Account.String(), by, Data{"role": g.Role, "grant": g.ID})
}

func (g Grant) Creation() Event             { return g.event("role.granted", g.Created) }
func (g Grant) Revocation(by Created) Event { return g.event("role.revoked", by) }

// PublicationEvent is for when a message is published.
func PublicationEvent(p Published, by model.AccountRef, publisher string, length int64, at time.Time) Event {
	return happened("message.published", p.Channel.Group, p.Channel.String(), Created{at, by.String()},
		Data{"message": p.Message, "name": p.Name, "publisher": publisher, "bytes": length})
}

// WithdrawalEvent is for when a message is withdrawn.
func WithdrawalEvent(ch model.ChannelRef, message, name string, why Note) Event {
	return audited("message.withdrawn", ch.Group, ch.String(), Created{why.At, why.Author}, Data{"message": message, "name": name, "reason": why.Text})
}

// RequeueEvent is for when a message is put back in a queue.
func RequeueEvent(s model.SubscriptionRef, message string, by model.AccountRef, at time.Time) Event {
	return audited("message.requeued", s.Group, s.String(), Created{at, by.String()}, Data{"message": message})
}

// NoteEvent is for when somebody adds a note.
func NoteEvent(s Subject, n Note) Event {
	return happened("note.added", s.Channel.Group, s.name(), Created{n.At, n.Author}, Data{"text": n.Text})
}

// EndingEvent is for when a publisher or a subscription ends.
func EndingEvent(s Subject, why Note) Event {
	kind := "publisher.ended"
	if s.Subscription != "" {
		kind = "subscription.ended"
	}
	return audited(kind, s.Channel.Group, s.name(), Created{why.At, why.Author}, Data{"reason": why.Text})
}

// SilenceEvent is for when alerts are silenced, or no longer are.
func SilenceEvent(s model.SubscriptionRef, until time.Time, why Note) Event {
	d := Data{"note": why.Text, "until": nil}
	if !until.IsZero() {
		d["until"] = until.UTC().Format(time.RFC3339)
	}
	return audited("subscription.silenced", s.Group, s.String(), Created{why.At, why.Author}, d)
}

// ReconfirmationEvent is for when somebody says that a subscription is needed.
func ReconfirmationEvent(s model.SubscriptionRef, n Note) Event {
	return audited("subscription.reconfirmed", s.Group, s.String(), Created{n.At, n.Author}, Data{"note": n.Text})
}

// MissedEvent is for when files were lost before a subscription collected them.
func MissedEvent(s model.SubscriptionRef, files int, at time.Time) Event {
	return happened("subscription.missed", s.Group, s.String(), By(at), Data{"files": files})
}

// ReclaimedEvent is for when files are removed to make room.
func ReclaimedEvent(r Removed, at time.Time) Event {
	return happened("storage.reclaimed", "", "server", By(at), Data{"files": len(r.Files), "bytes": r.Bytes})
}

// ReadingEvent is for when an administrator reads the content of a message.
func ReadingEvent(ch model.ChannelRef, message, name string, by Created) Event {
	return audited("message.read", ch.Group, ch.String(), by, Data{"message": message, "name": name})
}

// SupplyEvent is for when an administrator supplies it.
func SupplyEvent(ch model.ChannelRef, message, name string, by Created) Event {
	return audited("message.supplied", ch.Group, ch.String(), by, Data{"message": message, "name": name})
}

// DumpEvent is for when a channel is dumped.
func DumpEvent(ch model.ChannelRef, credentials bool, by Created) Event {
	return audited("channel.dumped", ch.Group, ch.String(), by, Data{"credentials": credentials})
}

// These are for when the clock is found to disagree with what is known about the
// time, and for when that is over.

func ClockJumpEvent(jump time.Duration, at time.Time) Event {
	return happened("clock.jumped", "", "server", By(at), Data{"seconds": int64(jump / time.Second)})
}

func ClockRightEvent(at time.Time) Event { return happened("clock.right", "", "server", By(at), nil) }

func ClockAcceptedEvent(jump time.Duration, by Created) Event {
	return audited("clock.accepted", "", "server", by, Data{"seconds": int64(jump / time.Second)})
}

// DamageEvent is for when stored content turns out to be damaged.
func DamageEvent(k content.Key, fault error, at time.Time) Event {
	return happened("content.damaged", "", "server", By(at), Data{"key": string(k), "fault": fault.Error()})
}

// Announced is what the event feed last said about a subscription or publisher.
// Such things come about because time passes, and nobody does anything, so
// Announce has to look for them.
type Announced struct {
	Health  Health    // of a subscription; empty for current
	Review  time.Time // the review date that was last said to have passed
	Overdue bool      // for a publisher
}

// Announce returns what there is to say about a subscription, and what will then
// have been said.
func (s Subscription) Announce(was Announced, now time.Time) (Announced, []Event) {
	var out []Event
	is := was
	if h := s.Health(now); h != was.Health && !(h == Current && was.Health == "") {
		is.Health = h
		d := Data{"silenced": s.Silenced(now), "waiting": s.Backlog.Messages}
		out = append(out, happened("subscription."+string(h), s.Group, s.String(), By(now), d))
	}
	if s.ReviewDue(now) && !s.ReviewBy.Equal(was.Review) {
		is.Review = s.ReviewBy
		out = append(out, happened("subscription.review_due", s.Group, s.String(), By(now), Data{"review_by": date(s.ReviewBy)}))
	}
	return is, out
}

// Announce does the same for a publisher.
func (p Publisher) Announce(was Announced, now time.Time) (Announced, []Event) {
	late := p.Overdue(now)
	if late == was.Overdue {
		return was, nil
	}
	kind := "publisher.current"
	if late {
		kind = "publisher.overdue"
	}
	return Announced{Overdue: late}, []Event{happened(kind, p.Group, p.String(), By(now), nil)}
}

// Grant gives an account a role in a group.
type Grant struct {
	ID      string
	Account model.AccountRef
	Role    string
	Group   string
	Created Created
}

// ChannelManager is the role of looking after all of a group's channels.
const ChannelManager = "channel_manager"

// Check reports whether the grant is acceptable.
func (g Grant) Check() error {
	if g.Role != ChannelManager {
		return model.InvalidField("role", "the only role that can be granted so far is %q, and not %q", ChannelManager, g.Role)
	}
	return model.AtField("account", g.Account.Check())
}
