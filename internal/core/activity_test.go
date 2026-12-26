package core_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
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
			_, err := s.Pending(ctx, by, archive(logs), "", 10, 0, nil)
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
		setMaximum(t, e.Catalogue, 14)
		e.then = func() {
			s.Now = func() time.Time { return time.Now().Add(15 * 24 * time.Hour) }
			wantTidied(t, s, core.Tidied{Missed: map[model.SubscriptionRef]int{archive(logs): 1}, Shredded: 1})
		}
		if _, _, err := s.Fetch(ctx, reader, archive(logs), ms.Messages[0].Message); !errors.Is(err, model.ErrSettled) {
			t.Errorf("Fetch = %v, want ErrSettled", err)
		}
	})
}

// setMaximum gives logs a deadline.
func setMaximum(t *testing.T, c catalogue.Catalogue, days int) {
	t.Helper()
	ch, err := c.GetChannel(ctx, logs)
	if err != nil {
		t.Fatal(err)
	}
	ch.MaxDays = &days
	if err := c.UpdateChannel(ctx, ch, catalogue.Created{At: time.Now(), By: "test"}); err != nil {
		t.Fatal(err)
	}
}

// small is a disk with room for 1000 bytes.
type small struct {
	content.Store
	other int64 // space that something else has taken
}

func (s *small) Space(ctx context.Context) (free, total int64, err error) {
	free = 1000 - s.other
	err = s.Keys(ctx, time.Now().Add(time.Hour), func(k content.Key) error {
		fp, err := k.Fingerprint()
		free -= fp.Length
		return err
	})
	return free, 1000, err
}

func TestMakingRoom(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		disk := &small{Store: s.Content}
		s.Content = disk
		now := time.Now()
		s.Now = func() time.Time { return now }
		var made []catalogue.Removed
		s.Reclaimed = func(r catalogue.Removed) { made = append(made, r) }
		send := func(size int) (string, model.Fingerprint) {
			t.Helper()
			data := contenttest.Data(size)
			if _, err := s.Accept(ctx, site, contenttest.Fingerprint(data), ""); err != nil {
				t.Fatal(err)
			}
			fp := upload(t, s, site, data)
			ms, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: site, Fingerprint: fp, Targets: []catalogue.Target{{Channel: logs}}, At: now, RememberUntil: now})
			if err != nil {
				t.Fatal(err)
			}
			return ms.Messages[0].Message, fp
		}
		refused := func(what string, size int) {
			t.Helper()
			before := countFiles(t, s)
			if _, err := s.Accept(ctx, site, contenttest.Fingerprint(contenttest.Data(size)), ""); !errors.Is(err, content.ErrNoSpace) {
				t.Errorf("%s: Accept = %v, want ErrNoSpace", what, err)
			}
			if after := countFiles(t, s); after != before {
				t.Errorf("%s: %d files became %d, though the upload was refused", what, before, after)
			}
		}

		// The floor is 100 bytes, so 900 can be used.
		m1, fp1 := send(300)
		send(300)
		send(300)
		refused("while all of it is owed, and safe", 1)
		if err := s.Acknowledge(ctx, reader, archive(logs), m1, fp1); err != nil {
			t.Fatal(err)
		}
		refused("while all of it is safe, though one has been collected", 1)

		now = now.Add(14 * 24 * time.Hour)
		wantTidied(t, s, core.Tidied{}) // which leaves everything, because nobody needs the room
		send(300)
		if len(made) != 1 || len(made[0].Files) != 1 || made[0].Bytes != 300 || len(made[0].Missed) != 0 {
			t.Errorf("made room with %+v", made)
		}
		if n := countFiles(t, s); n != 3 {
			t.Errorf("%d files are left, want 3", n)
		}
		refused("larger than what can go", 601)

		disk.other = 100
		wantTidied(t, s, core.Tidied{}) // even so
		send(200)
		if len(made) != 2 || len(made[1].Files) != 1 || made[1].Missed[archive(logs)] != 1 {
			t.Errorf("made room with %+v", made)
		}
		refused("larger than everything that can go", 900)
	})
}

func TestDeadlines(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		setMaximum(t, s.Catalogue, 20)
		now := time.Now()
		s.Now = func() time.Time { return now }
		fp := upload(t, s, site, contenttest.Data(100))
		if _, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: site, Fingerprint: fp, Targets: []catalogue.Target{{Channel: logs}}, At: now, RememberUntil: now}); err != nil {
			t.Fatal(err)
		}
		deadline := now.Truncate(time.Millisecond).Add(20 * 24 * time.Hour)
		if got, err := s.Tidy(ctx); err != nil || !got.Next.Equal(deadline) {
			t.Errorf("Tidy = %+v, %v; want the next at %s", got, err, deadline)
		}
		now = deadline
		wantTidied(t, s, core.Tidied{Shredded: 1, Missed: map[model.SubscriptionRef]int{archive(logs): 1}})
		if n := countFiles(t, s); n != 0 {
			t.Errorf("%d files are left after the deadline", n)
		}
	})
}
