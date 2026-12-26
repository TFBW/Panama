package core

import (
	"context"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// This file is for moving things between servers.

// Which messages to put in the dump of a channel.
type Which string

const (
	AllMessages  Which = "all"
	OwedMessages Which = "owed" // only those that somebody still waits for
	NoMessages   Which = "none"
)

// DumpChannel describes a channel, and what it needs, in a form that can be
// restored on another server.
//
// It is not taken all at one moment, so if somebody acknowledges a file
// meanwhile, the other server may offer it again. Nothing is left out.
func (s *Storage) DumpChannel(ctx context.Context, ref model.ChannelRef, which Which, credentials bool, by string) (catalogue.ChannelDump, error) {
	for tries := 3; ; tries-- {
		d, err := s.dumpChannel(ctx, ref, which, credentials, by)
		if err != nil {
			return d, err
		}
		// If something ended meanwhile, the dump may contradict itself, and no
		// server would take it. It is better to find out now.
		if _, err = d.Records(ref); err == nil {
			return d, nil
		} else if tries == 1 {
			return d, fmt.Errorf("dumping %s: %v", ref, err) // which is not the fault of whoever asked
		}
	}
}

func (s *Storage) dumpChannel(ctx context.Context, ref model.ChannelRef, which Which, credentials bool, by string) (d catalogue.ChannelDump, err error) {
	c := s.Catalogue
	d = catalogue.ChannelDump{Format: catalogue.DumpFormat, Made: catalogue.Created{At: s.Now().UTC(), By: by}, Channel: ref.String(),
		Groups: []catalogue.DumpedGroup{}, Accounts: []catalogue.DumpedAccount{}, Publishers: []catalogue.DumpedRelation{}, Subscriptions: []catalogue.DumpedRelation{},
		Notes: []catalogue.DumpedNote{}, Messages: []catalogue.DumpedMessage{}}
	ch, err := c.GetChannel(ctx, ref)
	if err != nil {
		return d, err
	}
	d.Record = catalogue.DumpedChannel{About: ch.About, Content: ch.Content, MinDays: ch.MinDays, MaxDays: ch.MaxDays, AlertAfterDays: ch.AlertAfterDays,
		Stage: ch.Stage, Notice: ch.Notice, Withdrawals: ch.Withdrawals, Created: ch.Created,
		Naming: ch.Naming, Open: ch.Open, MaxFile: ch.MaxFile, Published: ch.Published}
	needed := map[model.AccountRef]bool{}
	names := func(as []model.AccountRef) (out []string) {
		for _, a := range as {
			needed[a] = true
			out = append(out, a.String())
		}
		return out
	}

	// Messages first: whatever they refer to is then bound to be there.
	before := ""
	for which != NoMessages {
		ms, err := c.ListMessages(ctx, ref, before, batch)
		if err != nil {
			return d, err
		}
		for _, m := range ms {
			before = m.ID
			w := m.Withdrawal
			x := catalogue.DumpedMessage{ID: m.ID, Fingerprint: m.Fingerprint.String(), Name: m.Name, Description: m.Description, Publisher: m.Publisher, Account: m.By.String(),
				Uploaded: m.Uploaded, Published: m.Published, Withdrawn: w.At, WithdrawnBy: w.By, Reason: w.Reason, Deliveries: []catalogue.DumpedDelivery{}}
			for _, v := range m.Deliveries {
				state := v.State
				if state == catalogue.Claimed {
					state = catalogue.Waiting // whoever has it cannot finish it there
				}
				x.Deliveries = append(x.Deliveries, catalogue.DumpedDelivery{Subscription: v.Subscription, State: state, First: v.First, Last: v.Last, Settled: v.Settled})
			}
			if which == AllMessages || x.Owed() {
				needed[m.By] = true
				d.Messages = append(d.Messages, x)
			}
		}
		if len(ms) < batch {
			break
		}
	}
	slices.Reverse(d.Messages)

	about := []catalogue.Subject{{Channel: ref}}
	for p := (catalogue.Page{Limit: batch}); ; {
		xs, err := c.ListPublishers(ctx, ref, p)
		if err != nil {
			return d, err
		}
		for _, x := range xs {
			p.After = x.Publisher
			about = append(about, catalogue.Subject{Channel: ref, Publisher: x.Publisher})
			d.Publishers = append(d.Publishers, catalogue.DumpedRelation{Name: x.Publisher, About: x.About, Accounts: names(x.Accounts), Created: x.Created, Ended: x.Ended,
				ExpectedGapHours: x.ExpectedGapHours, LastPublished: x.LastPublished, Messages: x.Messages, Bytes: x.Bytes})
		}
		if len(xs) < p.Limit {
			break
		}
	}
	for p := (catalogue.Page{Limit: batch}); ; {
		xs, err := c.ListSubscriptions(ctx, ref, p)
		if err != nil {
			return d, err
		}
		for _, x := range xs {
			p.After = x.Subscription
			about = append(about, catalogue.Subject{Channel: ref, Subscription: x.Subscription})
			a := x.Activity
			d.Subscriptions = append(d.Subscriptions, catalogue.DumpedRelation{Name: x.Subscription, About: x.About, Accounts: names(x.Accounts), Created: x.Created, Ended: x.Ended,
				Depends: x.Depends, Queue: x.Queue, Earlier: x.Earlier, Courtesy: x.Courtesy, ReviewBy: x.ReviewBy, SilencedUntil: x.SilencedUntil, Seen: a.Seen, Fetched: a.Fetched, Acknowledged: a.Acknowledged, Missed: a.Missed,
				Acknowledgements: a.Acknowledgements, Misses: a.Misses})
		}
		if len(xs) < p.Limit {
			break
		}
	}
	for _, subject := range about {
		var notes []catalogue.DumpedNote
		for before := ""; ; {
			ns, err := c.ListNotes(ctx, subject, before, batch)
			if err != nil {
				return d, err
			}
			for _, n := range ns {
				before = n.ID
				notes = append(notes, catalogue.DumpedNote{Publisher: subject.Publisher, Subscription: subject.Subscription, At: n.At, Author: n.Author, Text: n.Text})
			}
			if len(ns) < batch {
				break
			}
		}
		slices.Reverse(notes)
		d.Notes = append(d.Notes, notes...)
	}

	groups := map[string]bool{ref.Group: true}
	accounts := slices.SortedFunc(maps.Keys(needed), func(a, b model.AccountRef) int { return strings.Compare(a.String(), b.String()) })
	for _, r := range accounts {
		groups[r.Group] = true
		a, err := c.GetAccount(ctx, r)
		if err != nil {
			return d, err
		}
		described := catalogue.DumpedAccount{Account: r.String(), Title: a.Title, Kind: a.Kind, Team: a.Team, Contact: a.Contact,
			StagingQuota: a.StagingQuota, Disabled: a.Disabled, Created: a.Created}
		if credentials {
			described.BelievedFrom = a.BelievedFrom
		}
		d.Accounts = append(d.Accounts, described)
		if !credentials {
			continue
		}
		ks, err := c.ListCredentials(ctx, r)
		if err != nil {
			return d, err
		}
		for _, k := range ks {
			x := catalogue.DumpedCredential{Account: r.String(), ID: k.ID, Title: k.Title, Created: k.Created}
			if t := k.Certificate; t == nil {
				x.Hash = k.Hash[:]
			} else {
				x.CA, x.Subject, x.DNSName, x.Expires, x.Pinned = t.CA, t.Subject, t.DNSName, t.Expires, t.Pinned
				if t.Pinned != nil {
					x.KeyHash = t.KeyHash[:]
				}
			}
			d.Credentials = append(d.Credentials, x)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		g, err := c.GetGroup(ctx, name)
		if err != nil {
			return d, err
		}
		d.Groups = append(d.Groups, catalogue.DumpedGroup{Name: g.Name, Title: g.Title, Team: g.Team, Contact: g.Contact, Created: g.Created})
	}
	inUTC(reflect.ValueOf(&d).Elem())
	return d, nil
}

// inUTC puts every time in a structure into UTC, because the zone of this server
// means nothing to another.
func inUTC(v reflect.Value) {
	if t, ok := v.Addr().Interface().(*time.Time); ok {
		*t = t.UTC()
		return
	}
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			inUTC(v.Field(i))
		}
	case reflect.Slice:
		for i := range v.Len() {
			inUTC(v.Index(i))
		}
	}
}

// Read opens the content of a message for an administrator, who need not be a
// subscriber. That does not count as collecting it, but it goes in the audit
// log.
func (s *Storage) Read(ctx context.Context, by model.AccountRef, ch model.ChannelRef, message string) (catalogue.Pending, io.ReadSeekCloser, error) {
	find := func() (p catalogue.Pending, err error) {
		m, err := s.Catalogue.GetMessage(ctx, ch, message)
		if err != nil {
			return p, err
		}
		if !m.Kept {
			return p, model.ErrNotKept
		} else if m.Damaged {
			return p, model.ErrDamaged
		}
		return catalogue.Pending{Message: m.ID, Fingerprint: m.Fingerprint, Name: m.Name, Content: m.Content}, nil
	}
	p, err := find()
	if err != nil {
		return p, nil, err
	}
	f, err := s.open(ctx, p, find)
	if err != nil {
		return p, nil, err
	}
	if err := s.Catalogue.Record(ctx, catalogue.ReadingEvent(ch, message, p.Name, catalogue.Created{At: s.Now(), By: by.String()})); err != nil {
		_ = f.Close()
		return p, nil, err
	}
	return p, f, nil
}

// Supply stores the content of a message that is damaged or missing. Accept
// says whether to receive it.
func (s *Storage) Supply(ctx context.Context, by model.AccountRef, ch model.ChannelRef, message string, r io.Reader) error {
	m, err := s.CanSupply(ctx, ch, message)
	if err != nil {
		return err
	}
	// Whatever arrives stays apart from the account's own uploads, and a new
	// attempt starts from the beginning.
	_, key, err := s.Content.Write(ctx, "supply "+by.String(), m.Fingerprint, 0, r)
	if err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)
	old, err := s.Catalogue.Supply(ctx, key, s.Now())
	if err != nil {
		_ = s.Content.Delete(ctx, key) // and if that fails, Tidy will see to it
		return err
	}
	_ = s.Content.Delete(ctx, old)
	return s.Catalogue.Record(ctx, catalogue.SupplyEvent(ch, message, m.Name, catalogue.Created{At: s.Now(), By: by.String()}))
}

// CanSupply says whether Supply would be of use, and has room.
func (s *Storage) CanSupply(ctx context.Context, ch model.ChannelRef, message string) (catalogue.Message, error) {
	m, err := s.Catalogue.GetMessage(ctx, ch, message)
	switch {
	case err != nil:
		return m, err
	case !m.Kept:
		return m, model.ErrNotKept
	case !m.Damaged:
		return m, fmt.Errorf("%w: the content is here, and there is nothing wrong with it", model.ErrExists)
	}
	if room, err := s.makeRoom(ctx, m.Fingerprint.Length); err != nil {
		return m, err
	} else if !room {
		return m, content.ErrNoSpace
	}
	return m, nil
}

// Reconcile compares the files that there are with those that there should be,
// after the database was restored.
func (s *Storage) Reconcile(ctx context.Context) (present, missing int, err error) {
	var keys []content.Key
	if err := s.Content.Keys(ctx, time.Now().Add(time.Hour), func(k content.Key) error { keys = append(keys, k); return nil }); err != nil {
		return 0, 0, err
	}
	return s.Catalogue.Reconcile(ctx, keys, s.Now())
}
