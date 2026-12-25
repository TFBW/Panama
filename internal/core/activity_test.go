package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// failing is a catalogue that does not always work.
type failing struct {
	catalogue.Catalogue
	err error
}

func (f *failing) Seen(ctx context.Context, s catalogue.Sightings) error {
	if f.err != nil {
		return f.err
	}
	return f.Catalogue.Seen(ctx, s)
}

func TestRecordSeen(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		f := &failing{Catalogue: s.Catalogue}
		s.Catalogue = f
		start := time.Now().UTC().Truncate(time.Second)
		s.Now = func() time.Time { return start }
		seen := func(what string, wantAccount, wantSubscription, wantCredential time.Time) {
			t.Helper()
			a, err := s.Catalogue.GetAccount(ctx, reader)
			x, err2 := s.Catalogue.GetSubscription(ctx, archive(logs))
			cs, err3 := s.Catalogue.ListCredentials(ctx, reader)
			if err := errors.Join(err, err2, err3); err != nil || len(cs) != 1 {
				t.Fatal(err, cs)
			}
			if !a.LastSeen.Equal(wantAccount) || !x.Activity.Seen.Equal(wantSubscription) || !cs[0].LastUsed.Equal(wantCredential) {
				t.Errorf("%s: seen at %v, %v and %v; want %v, %v and %v", what, a.LastSeen, x.Activity.Seen, cs[0].LastUsed, wantAccount, wantSubscription, wantCredential)
			}
		}
		_, secret, err := s.NewSecret(ctx, reader, "x", "test")
		if err != nil {
			t.Fatal(err)
		}
		never := time.Time{}
		collect := func(by model.AccountRef) error {
			_, err := s.Pending(ctx, by, archive(logs), 10, 0, nil)
			return err
		}

		// Those who fail to prove who they are, or have no business here, do not count.
		if _, err := s.Authenticate(ctx, reader, "wrong"); err == nil {
			t.Error("a wrong secret was accepted")
		}
		if err := collect(other); !errors.Is(err, model.ErrNotSubscriber) {
			t.Error(err)
		}
		if err := s.RecordSeen(ctx); err != nil {
			t.Fatal(err)
		}
		seen("strangers", never, never, never)

		_, err = s.Authenticate(ctx, reader, secret)
		if err := errors.Join(err, collect(reader)); err != nil {
			t.Fatal(err)
		}
		f.err = errors.New("the disk is full")
		if err := s.RecordSeen(ctx); !errors.Is(err, f.err) {
			t.Errorf("RecordSeen = %v", err)
		}
		seen("while the disk is full", never, never, never)
		f.err = nil
		if err := s.RecordSeen(ctx); err != nil {
			t.Fatal(err)
		}
		seen("afterwards", start, start, start)
	})
}

func TestFollowUp(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		start := time.Now().UTC().Truncate(time.Second)
		now := start
		s.Now = func() time.Time { return now }
		publish := func() (string, model.Fingerprint) {
			t.Helper()
			fp := upload(t, s, site, contenttest.Data(100))
			ms, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: site, Fingerprint: fp, Targets: []catalogue.Target{{Channel: logs}}, At: now, RememberUntil: now})
			if err != nil || len(ms.Messages) != 1 {
				t.Fatal(ms, err)
			}
			return ms.Messages[0].Message, fp
		}
		for range 5 {
			m, fp := publish()
			if err := s.Acknowledge(ctx, reader, archive(logs), m, fp); err != nil {
				t.Fatal(err)
			}
			now = now.Add(6 * time.Hour)
		}
		publish()
		if _, err := s.Catalogue.AddNote(ctx, catalogue.Subject{Channel: logs, Subscription: "archive"}, catalogue.Note{At: now, Author: "isp/site", Text: "I rang them"}); err != nil {
			t.Fatal(err)
		}
		waiting := now
		now = now.Add(9 * 24 * time.Hour)
		f, err := s.FollowUp(ctx, archive(logs))
		if err != nil {
			t.Fatal(err)
		}
		if f.UsualInterval != 6*time.Hour || len(f.Notes) != 1 || f.Channel.ChannelRef != logs || f.Subscription.Health(now) != catalogue.Late || !f.Subscription.FirstLoss().Equal(waiting.Add(14*24*time.Hour)) {
			t.Errorf("FollowUp = %+v", f)
		}
		if !strings.Contains(f.Draft, "every 6 hours") || !strings.Contains(f.Draft, "1 file is waiting (100 bytes)") {
			t.Error(f.Draft)
		}
		if _, err := s.FollowUp(ctx, model.SubscriptionRef{ChannelRef: logs, Subscription: "x"}); !errors.Is(err, model.ErrNotFound) {
			t.Error(err)
		}
	})
}

// expiring is a catalogue that removes a message just after it says where its
// content is.
type expiring struct {
	catalogue.Catalogue
	then func()
}

func (e *expiring) Fetch(ctx context.Context, by model.AccountRef, sub model.SubscriptionRef, message string, at time.Time) (catalogue.Pending, error) {
	p, err := e.Catalogue.Fetch(ctx, by, sub, message, at)
	if e.then != nil && err == nil {
		then := e.then
		e.then = nil
		then()
	}
	return p, err
}

// A file that reaches its age limit while somebody asks for it is gone, and that
// is not a fault.
func TestExpiryDuringFetch(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		fp := upload(t, s, site, contenttest.Data(100))
		ms, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: site, Fingerprint: fp, Targets: []catalogue.Target{{Channel: logs}}, At: s.Now(), RememberUntil: s.Now()})
		if err != nil {
			t.Fatal(err)
		}
		e := &expiring{Catalogue: s.Catalogue}
		s.Catalogue = e
		e.then = func() {
			s.Now = func() time.Time { return time.Now().Add(15 * 24 * time.Hour) }
			wantTidied(t, s, core.Tidied{Missed: map[model.SubscriptionRef]int{archive(logs): 1}, Unneeded: 1})
		}
		if _, _, err := s.Fetch(ctx, reader, archive(logs), ms.Messages[0].Message); !errors.Is(err, model.ErrSettled) {
			t.Errorf("Fetch = %v, want ErrSettled", err)
		}
	})
}

// Content stays for a while after the last subscriber has it, and then goes.
func TestKeptAWhile(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		s.Settings.KeepUnneeded = 24 * time.Hour
		now := time.Now()
		s.Now = func() time.Time { return now }
		fp := upload(t, s, site, contenttest.Data(100))
		ms, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: site, Fingerprint: fp, Targets: []catalogue.Target{{Channel: logs}}, At: now, RememberUntil: now})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Acknowledge(ctx, reader, archive(logs), ms.Messages[0].Message, fp); err != nil {
			t.Fatal(err)
		}
		wantTidied(t, s, core.Tidied{})
		now = now.Add(23 * time.Hour)
		wantTidied(t, s, core.Tidied{})
		now = now.Add(time.Hour)
		wantTidied(t, s, core.Tidied{Unneeded: 1})
	})
}
