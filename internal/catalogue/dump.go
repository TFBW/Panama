package catalogue

import (
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// This file defines the portable form of a channel, for moving it to another
// server. It has everything but the files. The names in it are part of the
// format, so do not change them.

// DumpFormat is the version of the format.
const DumpFormat = 1

// ChannelDump is a channel, and what it needs.
type ChannelDump struct {
	Format        int                `json:"panama_channel_dump"`
	Made          Created            `json:"made"`
	Channel       string             `json:"channel"`
	Record        DumpedChannel      `json:"record"`
	Groups        []DumpedGroup      `json:"groups"`
	Accounts      []DumpedAccount    `json:"accounts"`
	Publishers    []DumpedRelation   `json:"publishers"`
	Subscriptions []DumpedRelation   `json:"subscriptions"`
	Notes         []DumpedNote       `json:"notes"`    // oldest first
	Messages      []DumpedMessage    `json:"messages"` // oldest first
	Credentials   []DumpedCredential `json:"credentials,omitempty"`
}

type DumpedGroup struct {
	Name    string  `json:"name"`
	Title   string  `json:"title,omitempty"`
	Team    string  `json:"team,omitempty"`
	Contact string  `json:"contact,omitempty"`
	Created Created `json:"created"`
}

type DumpedAccount struct {
	Account      string  `json:"account"`
	Title        string  `json:"title,omitempty"`
	Kind         Kind    `json:"kind"`
	Team         string  `json:"team,omitempty"`
	Contact      string  `json:"contact,omitempty"`
	StagingQuota *int64  `json:"staging_quota_bytes,omitempty"`
	Disabled     bool    `json:"disabled,omitempty"`
	Created      Created `json:"created"`

	// BelievedFrom does the work of a credential, so it goes only with those.
	BelievedFrom []string `json:"believed_from,omitempty"`
}

type DumpedCredential struct {
	Account string    `json:"account"`
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Hash    []byte    `json:"secret_hash,omitempty"` // of a secret; it is of no use for signing in
	Pinned  []byte    `json:"certificate,omitempty"`
	KeyHash []byte    `json:"certificate_key_hash,omitempty"`
	CA      string    `json:"ca,omitempty"`
	Subject string    `json:"subject,omitempty"`
	DNSName string    `json:"dns_name,omitempty"`
	Expires time.Time `json:"expires,omitzero"`
	Created Created   `json:"created"`
}

type DumpedChannel struct {
	About
	Content        string   `json:"content,omitempty"`
	MinDays        int      `json:"min_days"`
	MaxDays        *int     `json:"max_days,omitempty"`
	AlertAfterDays *float64 `json:"alert_after_days,omitempty"`
	Naming         Naming   `json:"naming,omitzero"`
	Open           bool     `json:"open,omitempty"`
	MaxFile        *int64   `json:"max_file_bytes,omitempty"`
	Published      int64    `json:"published,omitempty"`
	Stage          Stage    `json:"stage"`
	Notice         string   `json:"notice,omitempty"`
	Withdrawals    int64    `json:"withdrawals,omitempty"`
	Created        Created  `json:"created"`
}

// DumpedRelation is a publisher or a subscription.
type DumpedRelation struct {
	Name string `json:"name"`
	About
	Accounts []string  `json:"accounts"`
	Created  Created   `json:"created"`
	Ended    time.Time `json:"ended,omitzero"`

	ExpectedGapHours *float64  `json:"expected_gap_hours,omitempty"`
	LastPublished    time.Time `json:"last_published,omitzero"`
	Messages         int64     `json:"messages,omitempty"`
	Bytes            int64     `json:"bytes,omitempty"`

	Depends          string    `json:"depends,omitempty"`
	Queue            bool      `json:"queue,omitempty"`
	Earlier          bool      `json:"backlog,omitempty"`
	Courtesy         bool      `json:"courtesy,omitempty"`
	ReviewBy         time.Time `json:"review_by,omitzero"`
	SilencedUntil    time.Time `json:"silenced_until,omitzero"`
	Seen             time.Time `json:"last_seen,omitzero"`
	Fetched          time.Time `json:"last_fetched,omitzero"`
	Acknowledged     time.Time `json:"last_acknowledged,omitzero"`
	Missed           time.Time `json:"last_missed,omitzero"`
	Acknowledgements int64     `json:"acknowledgements,omitempty"`
	Misses           int64     `json:"misses,omitempty"`
}

type DumpedNote struct {
	Publisher    string    `json:"publisher,omitempty"`
	Subscription string    `json:"subscription,omitempty"`
	At           time.Time `json:"at"`
	Author       string    `json:"author"`
	Text         string    `json:"text"`
}

type DumpedMessage struct {
	ID          string           `json:"id"`
	Fingerprint string           `json:"fingerprint"`
	Name        string           `json:"name"`
	Description string           `json:"description,omitempty"`
	Publisher   string           `json:"publisher"`
	Account     string           `json:"account"`
	Uploaded    bool             `json:"uploaded"`
	Published   time.Time        `json:"published"`
	Withdrawn   time.Time        `json:"withdrawn,omitzero"`
	WithdrawnBy string           `json:"withdrawn_by,omitempty"`
	Reason      string           `json:"withdrawal_reason,omitempty"`
	Deliveries  []DumpedDelivery `json:"deliveries"`
}

type DumpedDelivery struct {
	Subscription string    `json:"subscription"`
	State        State     `json:"state"`
	First        time.Time `json:"first_fetched,omitzero"`
	Last         time.Time `json:"last_fetched,omitzero"`
	Settled      time.Time `json:"settled,omitzero"`
}

// Owed reports whether somebody is still waiting for a message.
func (m DumpedMessage) Owed() bool {
	return slices.ContainsFunc(m.Deliveries, func(d DumpedDelivery) bool { return d.State == Waiting })
}

// Records are what a dump turns into, once it has been checked.
type Records struct {
	Groups        []Group
	Accounts      []Account
	Credentials   []Credential
	Channel       Channel
	Publishers    []Publisher
	Subscriptions []Subscription
	Notes         []RestoredNote
	Messages      []RestoredMessage
}

type RestoredNote struct {
	About Subject
	Note
}

type RestoredMessage struct {
	Message
	Account model.AccountRef
	Owed    bool
}

var messageID = regexp.MustCompile(`^[0-9a-z]{1,64}$`)

// Records checks a dump and turns it into records for the channel called as. A
// dump that was made by Panama is always acceptable, but somebody may have
// edited it.
func (d ChannelDump) Records(as model.ChannelRef) (out Records, err error) {
	bad := func(format string, args ...any) error {
		return fmt.Errorf("%w: the dump %s", model.ErrInvalid, fmt.Sprintf(format, args...))
	}
	if d.Format != DumpFormat {
		return out, bad("is in format %d, and this version of Panama reads only %d", d.Format, DumpFormat)
	}
	groups, accounts := map[string]bool{}, map[string]model.AccountRef{}
	for _, g := range d.Groups {
		if groups[g.Name] {
			return out, bad("has group %s twice", g.Name)
		}
		groups[g.Name] = true
		out.Groups = append(out.Groups, Group{Name: g.Name, Title: g.Title, Team: g.Team, Contact: g.Contact, Created: g.Created})
		if err := out.Groups[len(out.Groups)-1].Check(); err != nil {
			return out, err
		}
	}
	find := func(text string) (model.AccountRef, error) {
		if a, ok := accounts[text]; ok {
			return a, nil
		}
		return model.AccountRef{}, bad("mentions account %q, and does not describe it", text)
	}
	for _, a := range d.Accounts {
		ref, err := model.ParseAccountRef(a.Account)
		if err != nil {
			return out, err
		}
		if _, twice := accounts[a.Account]; twice || !groups[ref.Group] {
			return out, bad("has account %s twice, or without its group", a.Account)
		}
		accounts[a.Account] = ref
		r := Account{AccountRef: ref, Title: a.Title, Kind: a.Kind, Team: a.Team, Contact: a.Contact, StagingQuota: a.StagingQuota, Disabled: a.Disabled, BelievedFrom: a.BelievedFrom, Created: a.Created}
		if err := r.Check(); err != nil {
			return out, err
		}
		out.Accounts = append(out.Accounts, r)
	}
	for _, c := range d.Credentials {
		ref, err := find(c.Account)
		if err != nil {
			return out, err
		}
		k := Credential{Account: ref, ID: c.ID, Title: c.Title, Created: c.Created}
		switch {
		case c.ID == "" || len(c.Hash) != 0 && len(c.Hash) != 32 || len(c.KeyHash) != 0 && len(c.KeyHash) != 32 || (len(c.Pinned) == 0) != (len(c.KeyHash) == 0):
			return out, bad("has a credential of %s that makes no sense", c.Account)
		case len(c.Hash) == 32:
			copy(k.Hash[:], c.Hash)
		default:
			k.Certificate = &Certificate{CA: c.CA, Subject: c.Subject, DNSName: c.DNSName, Expires: c.Expires}
			if len(c.Pinned) > 0 {
				k.Certificate.Pinned = c.Pinned
				copy(k.Certificate.KeyHash[:], c.KeyHash)
			}
		}
		if err := k.Check(); err != nil {
			return out, err
		}
		out.Credentials = append(out.Credentials, k)
	}
	r := d.Record
	out.Channel = Channel{ChannelRef: as, About: r.About, Content: r.Content, Stage: r.Stage, Notice: r.Notice, Withdrawals: r.Withdrawals, Created: r.Created,
		Naming: r.Naming, Open: r.Open, MaxFile: r.MaxFile, Published: r.Published,
		Retention: Retention{MinDays: r.MinDays, MaxDays: r.MaxDays, AlertAfterDays: r.AlertAfterDays}}
	if err := out.Channel.Check(); err != nil {
		return out, err
	}
	all := func(texts []string) (refs []model.AccountRef, err error) {
		for _, t := range texts {
			r, err := find(t)
			if err != nil {
				return nil, err
			}
			refs = append(refs, r)
		}
		return refs, nil
	}
	publishers, subscriptions := map[string]bool{}, map[string]bool{}
	courtesies := map[string]bool{}
	for _, p := range d.Publishers {
		r := Publisher{PublisherRef: model.PublisherRef{ChannelRef: as, Publisher: p.Name}, About: p.About, ExpectedGapHours: p.ExpectedGapHours, Created: p.Created,
			LastPublished: p.LastPublished, Messages: p.Messages, Bytes: p.Bytes, Ended: p.Ended}
		if r.Accounts, err = all(p.Accounts); err != nil {
			return out, err
		}
		if err := r.Check(); err != nil {
			return out, err
		}
		if publishers[p.Name] {
			return out, bad("has publisher %s twice", p.Name)
		}
		publishers[p.Name] = true
		out.Publishers = append(out.Publishers, r)
	}
	for _, s := range d.Subscriptions {
		r := Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: as, Subscription: s.Name}, About: s.About, Depends: s.Depends, Queue: s.Queue, Earlier: s.Earlier, Courtesy: s.Courtesy, ReviewBy: s.ReviewBy,
			Created: s.Created, SilencedUntil: s.SilencedUntil, Ended: s.Ended,
			Activity: Activity{Seen: s.Seen, Fetched: s.Fetched, Acknowledged: s.Acknowledged, Missed: s.Missed, Acknowledgements: s.Acknowledgements, Misses: s.Misses}}
		if r.Accounts, err = all(s.Accounts); err != nil {
			return out, err
		}
		if err := r.Check(); err != nil {
			return out, err
		}
		if subscriptions[s.Name] {
			return out, bad("has subscription %s twice", s.Name)
		}
		subscriptions[s.Name], courtesies[s.Name] = !r.Ended.IsZero(), s.Courtesy
		out.Subscriptions = append(out.Subscriptions, r)
	}
	for _, n := range d.Notes {
		_, known := subscriptions[n.Subscription]
		if n.Publisher != "" && (n.Subscription != "" || !publishers[n.Publisher]) || n.Subscription != "" && !known {
			return out, bad("has a note about something that is not in it")
		}
		out.Notes = append(out.Notes, RestoredNote{Subject{as, n.Publisher, n.Subscription}, Note{At: n.At, Author: n.Author, Text: n.Text}})
	}
	ids := map[string]bool{}
	for _, m := range d.Messages {
		fp, err := model.ParseFingerprint(m.Fingerprint)
		if err != nil {
			return out, err
		}
		if !messageID.MatchString(m.ID) || ids[m.ID] || !publishers[m.Publisher] || m.Published.IsZero() || checkOptionalName(m.Name) != nil || len(m.Description) > MaxDescription {
			return out, bad("has a message, %q, that makes no sense", m.ID)
		}
		ids[m.ID] = true
		r := RestoredMessage{Owed: m.Owed(), Message: Message{ID: m.ID, Fingerprint: fp, Name: m.Name, Description: m.Description, Publisher: m.Publisher, Published: m.Published,
			Uploaded: m.Uploaded, Withdrawal: Withdrawal{m.Withdrawn, m.WithdrawnBy, m.Reason}}}
		if r.Account, err = find(m.Account); err != nil {
			return out, err
		}
		seen := map[string]bool{}
		for _, x := range m.Deliveries {
			ended, known := subscriptions[x.Subscription]
			known = known && !courtesies[x.Subscription]
			settled := x.State == Acknowledged || x.State == Missed || x.State == Cancelled
			if !known || seen[x.Subscription] || settled == x.Settled.IsZero() || !settled && (x.State != Waiting || ended || !m.Withdrawn.IsZero() || !out.Channel.Stage.Collecting()) {
				return out, bad("has a delivery of message %s to %s that makes no sense", m.ID, x.Subscription)
			}
			seen[x.Subscription] = true
			r.Deliveries = append(r.Deliveries, Delivery(x))
		}
		out.Messages = append(out.Messages, r)
	}
	return out, nil
}

// Restored says what restoring a channel did, or would do.
type Restored struct {
	Channel  model.ChannelRef
	Groups   []string           // that were created
	Accounts []model.AccountRef // that were created
	Existing []model.AccountRef // that were there already, and were left as they are
	Messages int
	Owed     int           // messages that somebody still waits for
	Missing  []content.Key // stands in for files that are needed and are not here, or are damaged
}

// RestorationNote is the note to add to a channel that was restored.
func RestorationNote(d ChannelDump, by Created) Note {
	return Note{At: by.At, Author: Automatic, Text: fmt.Sprintf("Restored by %s from a dump of %s, which %s made on %s.",
		by.By, d.Channel, d.Made.By, d.Made.At.UTC().Format("2 January 2006 at 15:04 MST"))}
}

// RestorationEvent is for when a channel is restored.
func RestorationEvent(r Restored, d ChannelDump, by Created) Event {
	return audited("channel.restored", r.Channel.Group, r.Channel.String(), by, Data{"from": d.Channel, "made": d.Made.At.UTC().Format(time.RFC3339), "messages": r.Messages,
		"owed": r.Owed, "missing": len(r.Missing), "accounts_created": names(r.Accounts), "accounts_existing": names(r.Existing)})
}
