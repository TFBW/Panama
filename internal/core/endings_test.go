package core_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/memory"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/content/fsstore"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

func publishTo(t *testing.T, s *core.Storage, fp model.Fingerprint, chs ...model.ChannelRef) []catalogue.Published {
	t.Helper()
	var ts []catalogue.Target
	for _, ch := range chs {
		ts = append(ts, catalogue.Target{Channel: ch})
	}
	p, err := s.Publish(ctx, site, fp, ts, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return p.Messages
}

func TestWithdrawDeletesAtOnce(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		ms := publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs, audit)
		why := catalogue.Note{At: time.Now(), Author: "x", Text: "Oops"}
		for i, left := range []int{1, 0} {
			if err := s.Withdraw(ctx, site, ms[i].Channel, ms[i].Message, why); err != nil {
				t.Fatal(err)
			}
			if n := countFiles(t, s); n != left {
				t.Errorf("after withdrawing %d, %d files are left, want %d", i+1, n, left)
			}
		}
	})
}

// Rubbish must go before anything that somebody has published.
func TestRubbishGoesFirst(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		s.Content = &small{Store: s.Content}
		done := upload(t, s, site, contenttest.Data(400))
		m := publishTo(t, s, done, logs)[0]
		if err := s.Acknowledge(ctx, reader, archive(logs), m.Message, done); err != nil {
			t.Fatal(err)
		}
		unwanted := upload(t, s, site, contenttest.Data(400))
		if err := s.Discard(ctx, site, unwanted); err != nil {
			t.Fatal(err)
		}
		s.Reclaimed = func(r catalogue.Removed) { t.Errorf("reclaimed %+v", r) }
		if _, err := s.Accept(ctx, site, contenttest.Fingerprint(contenttest.Data(400)), ""); err != nil {
			t.Fatal(err)
		}
		if n := countFiles(t, s); n != 1 {
			t.Errorf("%d files are left, want 1", n)
		}
	})
}

func TestOldRecordsGo(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		setMaximum(t, s.Catalogue, 14)
		now := time.Now()
		s.Now = func() time.Time { return now }
		publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs)
		now = now.Add(20 * 24 * time.Hour)
		wantTidied(t, s, core.Tidied{Shredded: 1, Missed: map[model.SubscriptionRef]int{archive(logs): 1}})
		now = now.Add(379 * 24 * time.Hour)
		wantTidied(t, s, core.Tidied{})
		now = now.Add(2 * 24 * time.Hour)
		wantTidied(t, s, core.Tidied{Pruned: 1})
	})
}

func TestCheckContent(t *testing.T) {
	dir := t.TempDir()
	files, err := fsstore.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	s := &core.Storage{Content: files, Catalogue: memory.New(), Settings: core.DefaultSettings}
	if err := setUp(s.Catalogue); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Millisecond)
	s.Now = func() time.Time { return now }
	var faults []string
	s.Damaged = func(_ content.Key, fault error) { faults = append(faults, fault.Error()) }
	const every = 48 * time.Hour
	check := func(what string, want time.Duration, n int) {
		t.Helper()
		if got, err := s.CheckContent(ctx, every); got != want || err != nil {
			t.Errorf("%s: %s, %v; want %s", what, got, err, want)
		}
		if len(faults) != n {
			t.Errorf("%s: the faults are %q, want %d", what, faults, n)
		}
	}
	check("nothing there", time.Hour, 0)
	fp := upload(t, s, site, contenttest.Data(3<<20))
	m := publishTo(t, s, fp, logs)[0]
	check("just arrived", time.Hour, 0)
	now = now.Add(every - time.Minute)
	check("nearly due", time.Minute, 0)
	now = now.Add(time.Minute)
	check("due", 0, 0)
	check("done", time.Hour, 0)

	path := ""
	filepath.WalkDir(dir, func(p string, d os.DirEntry, _ error) error {
		if info, err := d.Info(); err == nil && info.Size() == 3<<20 {
			path = p
		}
		return nil
	})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, 0o600)
	spoil := func(b []byte) {
		t.Helper()
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		now = now.Add(every)
	}
	b[2_000_000] ^= 1 // a single bit
	spoil(b)
	check("one bit wrong", 0, 1)
	if _, _, err := s.Fetch(ctx, reader, archive(logs), m.Message); !errors.Is(err, model.ErrDamaged) {
		t.Errorf("Fetch = %v, want ErrDamaged", err)
	}
	b[2_000_000] ^= 1
	spoil(b)
	check("right again", 0, 1)
	if _, f, err := s.Fetch(ctx, reader, archive(logs), m.Message); err != nil {
		t.Errorf("Fetch = %v", err)
	} else {
		f.Close()
	}
	spoil(b[:3_000_000])
	check("cut short", 0, 2)
	now = now.Add(every)
	check("still cut short, which is no news", 0, 2)
	spoil(b)
	check("whole again", 0, 2)
	now = now.Add(every)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("missing", 0, 3)

	// Somebody sends it again. The spoilt copy goes, and it can be collected.
	b[2_000_000] ^= 0
	if staged, err := s.Accept(ctx, other, fp, ""); staged || err != nil {
		t.Fatalf("Accept = %v, %v; want to receive it", staged, err)
	}
	upload(t, s, other, b)
	if _, f, err := s.Fetch(ctx, reader, archive(logs), m.Message); err != nil {
		t.Errorf("Fetch after repairing it = %v", err)
	} else {
		f.Close()
	}
	if n := countFiles(t, s); n != 1 {
		t.Errorf("%d files are held, want 1", n)
	}

	stopped, cancel := context.WithCancel(ctx)
	cancel()
	now = now.Add(every)
	if _, err := s.CheckContent(stopped, every); !errors.Is(err, context.Canceled) || len(faults) != 3 {
		t.Errorf("when stopped: %v, and the faults are %q", err, faults)
	}
}

// Somebody repairs a damaged file just as somebody else fetches it.
func TestRepairDuringFetch(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		data := contenttest.Data(100)
		fp := upload(t, s, site, data)
		m := publishTo(t, s, fp, logs)[0]
		s.Damaged = func(_ content.Key, fault error) { t.Errorf("reported as damaged: %v", fault) }
		e := &expiring{Catalogue: s.Catalogue}
		s.Catalogue = e
		e.then = func() {
			p, err := s.Catalogue.Fetch(ctx, reader, archive(logs), m.Message, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.Catalogue.Checked(ctx, p.Content, time.Now(), false); err != nil {
				t.Fatal(err)
			}
			upload(t, s, other, data)
		}
		_, f, err := s.Fetch(ctx, reader, archive(logs), m.Message)
		if err != nil {
			t.Fatalf("Fetch = %v", err)
		}
		f.Close()
	})
}

// broken is a store that cannot open anything for now.
type broken struct{ content.Store }

func (broken) Open(context.Context, content.Key) (io.ReadSeekCloser, error) {
	return nil, errors.New("too many open files")
}

func TestBusyIsNotDamaged(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		m := publishTo(t, s, upload(t, s, site, contenttest.Data(100)), logs)[0]
		s.Damaged = func(_ content.Key, fault error) { t.Errorf("reported as damaged: %v", fault) }
		working := s.Content
		s.Content = broken{working}
		if _, _, err := s.Fetch(ctx, reader, archive(logs), m.Message); err == nil || errors.Is(err, model.ErrDamaged) {
			t.Errorf("Fetch = %v", err)
		}
		if _, err := s.CheckContent(ctx, 0); err == nil {
			t.Error("CheckContent did not say that it could not look")
		}
		s.Content = working
		if _, f, err := s.Fetch(ctx, reader, archive(logs), m.Message); err != nil {
			t.Errorf("afterwards, Fetch = %v", err)
		} else {
			f.Close()
		}
	})
}

// vanishing deletes a file, and the record of it, just as somebody opens it.
type vanishing struct {
	content.Store
	first func()
}

func (v vanishing) Open(ctx context.Context, k content.Key) (io.ReadSeekCloser, error) {
	v.first()
	return v.Store.Open(ctx, k)
}

func TestDeletedDuringCheck(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		fp := upload(t, s, site, contenttest.Data(100))
		s.Damaged = func(_ content.Key, fault error) { t.Errorf("reported as damaged: %v", fault) }
		s.Content = vanishing{s.Content, func() {
			if err := s.Discard(ctx, site, fp); err != nil {
				t.Fatal(err)
			}
			wantTidied(t, s, core.Tidied{Unneeded: 1})
		}}
		if _, err := s.CheckContent(ctx, 0); err != nil {
			t.Error(err)
		}
	})
}
