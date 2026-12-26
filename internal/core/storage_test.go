package core_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/memory"
	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/content/fsstore"
	"github.com/TFBW/Panama/internal/content/memstore"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

var (
	ctx     = context.Background()
	site    = model.AccountRef{Group: "isp", Account: "site"}
	other   = model.AccountRef{Group: "isp", Account: "other"}
	logs    = model.ChannelRef{Group: "isp", Channel: "logs"}
	audit   = model.ChannelRef{Group: "isp", Channel: "audit"}
	reader  = model.AccountRef{Group: "isp", Account: "reader"}
	archive = func(c model.ChannelRef) model.SubscriptionRef {
		return model.SubscriptionRef{ChannelRef: c, Subscription: "archive"}
	}
)

// setUp creates two channels, each with one publisher and one subscription.
func setUp(c catalogue.Catalogue) error {
	about := catalogue.About{Purpose: "Testing", Team: "Tests"}
	errs := []error{c.CreateGroup(ctx, catalogue.Group{Name: "isp"})}
	for _, a := range []model.AccountRef{site, other, reader} {
		errs = append(errs, c.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: a}))
	}
	for _, ch := range []model.ChannelRef{logs, audit} {
		errs = append(errs,
			c.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: ch, About: about}),
			c.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: ch, Publisher: "p"}, About: about, Accounts: []model.AccountRef{site, other}}),
			c.CreateSubscription(ctx, catalogue.Subscription{SubscriptionRef: archive(ch), About: about, Accounts: []model.AccountRef{reader}}))
	}
	return errors.Join(errs...)
}

// each runs a test with the storage used in production, and that used in tests.
func each(t *testing.T, fn func(t *testing.T, s *core.Storage)) {
	run := func(name string, open func(t *testing.T) (content.Store, catalogue.Catalogue)) {
		t.Run(name, func(t *testing.T) {
			files, cat := open(t)
			if err := setUp(cat); err != nil {
				t.Fatal(err)
			}
			fn(t, &core.Storage{Content: files, Catalogue: cat, Settings: core.DefaultSettings, Now: time.Now})
		})
	}
	run("memory", kinds[0])
	run("disk", kinds[1])
}

// kinds open the storage used in tests, and that used in production.
var kinds = []func(t *testing.T) (content.Store, catalogue.Catalogue){
	func(*testing.T) (content.Store, catalogue.Catalogue) { return memstore.New(), memory.New() },
	func(t *testing.T) (content.Store, catalogue.Catalogue) {
		files, err := fsstore.Open(filepath.Join(t.TempDir(), "files"))
		if err != nil {
			t.Fatal(err)
		}
		cat, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "panama.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cat.Close(); files.Close() })
		return files, cat
	},
}

func upload(t *testing.T, s *core.Storage, by model.AccountRef, data []byte) model.Fingerprint {
	t.Helper()
	fp := contenttest.Fingerprint(data)
	if held, err := s.Upload(ctx, by, fp, "", 0, bytes.NewReader(data)); err != nil || held != fp.Length {
		t.Fatalf("Upload = %d, %v", held, err)
	}
	return fp
}

func countFiles(t *testing.T, s *core.Storage) int {
	t.Helper()
	n := 0
	if err := s.Content.Keys(ctx, time.Now().Add(time.Hour), func(content.Key) error { n++; return nil }); err != nil {
		t.Fatal(err)
	}
	return n
}

func wantTidied(t *testing.T, s *core.Storage, want core.Tidied) {
	t.Helper()
	if got, err := s.Tidy(ctx); err != nil || fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("Tidy = %+v, %v; want %+v", got, err, want)
	}
}

func TestContentIsStoredOnce(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		data := contenttest.Data(5000)
		upload(t, s, site, data)
		upload(t, s, other, data)
		upload(t, s, site, data)
		if n := countFiles(t, s); n != 1 {
			t.Errorf("%d copies are stored, want 1", n)
		}
		wantTidied(t, s, core.Tidied{})
	})
}

func TestTidy(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		kept := upload(t, s, site, contenttest.Data(100))
		if _, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: site, Fingerprint: kept, Targets: []catalogue.Target{{Channel: logs}}, At: s.Now(), RememberUntil: s.Now()}); err != nil {
			t.Fatal(err)
		}
		upload(t, s, site, contenttest.Data(100)) // never published
		part := contenttest.Data(100)
		if _, err := s.Upload(ctx, site, contenttest.Fingerprint(part), "", 0, bytes.NewReader(part[:50])); !errors.Is(err, content.ErrIncomplete) {
			t.Fatal(err)
		}
		// Content that a crash left behind before it could be recorded.
		orphan := contenttest.Data(100)
		if _, _, err := s.Content.Write(ctx, "x", contenttest.Fingerprint(orphan), 0, bytes.NewReader(orphan)); err != nil {
			t.Fatal(err)
		}

		wantTidied(t, s, core.Tidied{}) // all of it is recent
		if n := countFiles(t, s); n != 3 {
			t.Fatalf("%d files, want 3", n)
		}
		s.Now = func() time.Time { return time.Now().Add(25 * time.Hour) }
		wantTidied(t, s, core.Tidied{Orphans: 1})
		s.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
		wantTidied(t, s, core.Tidied{Unfinished: 1, Unpublished: map[model.AccountRef]int{site: 1}, Unneeded: 1})
		wantTidied(t, s, core.Tidied{})

		ps, err := s.Catalogue.Pending(ctx, reader, archive(logs), "", 10)
		if err != nil || len(ps) != 1 || ps[0].Fingerprint != kept {
			t.Fatalf("Pending = %v, %v", ps, err)
		}
		if f, err := s.Content.Open(ctx, ps[0].Content); err != nil {
			t.Errorf("published content was lost: %v", err)
		} else {
			f.Close()
		}
	})
}

func TestTidyInBatches(t *testing.T) {
	s := &core.Storage{Content: memstore.New(), Catalogue: memory.New(), Settings: core.DefaultSettings, Now: time.Now}
	if err := setUp(s.Catalogue); err != nil {
		t.Fatal(err)
	}
	for range 1001 {
		upload(t, s, site, contenttest.Data(32))
		orphan := contenttest.Data(32)
		s.Content.Write(ctx, "x", contenttest.Fingerprint(orphan), 0, bytes.NewReader(orphan))
	}
	s.Now = func() time.Time { return time.Now().Add(8 * 24 * time.Hour) }
	wantTidied(t, s, core.Tidied{Unpublished: map[model.AccountRef]int{site: 1001}, Unneeded: 1001, Orphans: 1001})
}

// A bad name must be refused before the client has sent the whole file.
func TestBadNameIsRefusedFirst(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		data := contenttest.Data(100)
		r := bytes.NewReader(data)
		if _, err := s.Upload(ctx, site, contenttest.Fingerprint(data), "a/b", 0, r); !errors.Is(err, model.ErrInvalid) || r.Len() != 100 {
			t.Errorf("Upload = %v, with %d bytes unread", err, r.Len())
		}
	})
}
