package fsstore

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
)

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestStore(t *testing.T) {
	contenttest.Run(t, func(t *testing.T) content.Store { return open(t, t.TempDir()) })
}

func TestSurvivesReopening(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	data := contenttest.Data(5000)
	fp := contenttest.Fingerprint(data)
	s := open(t, dir)
	if _, _, err := s.Write(ctx, "a", fp, 0, bytes.NewReader(data[:2000])); !errors.Is(err, content.ErrIncomplete) {
		t.Fatal(err)
	}
	s.Close()
	s = open(t, dir)
	if held, err := s.Held(ctx, "a", fp); held != 2000 || err != nil {
		t.Fatalf("Held = %d, %v", held, err)
	}
	_, key, err := s.Write(ctx, "a", fp, 2000, bytes.NewReader(data[2000:]))
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	r, err := open(t, dir).Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
}

func TestOnlyOneAtATime(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	if _, err := Open(dir); !errors.Is(err, ErrInUse) {
		t.Fatalf("second Open = %v, want ErrInUse", err)
	}
	s.Close()
	open(t, dir)
}

// An upload can receive its last byte, be interrupted, and be finished days
// later. It must count as newly stored, or cleaning up could remove it before
// the catalogue has recorded it.
func TestAgeIsWhenStored(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	s := open(t, dir)
	data := contenttest.Data(5000)
	fp := contenttest.Fingerprint(data)
	path := s.partialPath("a", fp)
	if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, data, 0o600)); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-72 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Write(ctx, "a", fp, 5000, bytes.NewReader(nil)); err != nil {
		t.Fatal(err)
	}
	if err := s.Keys(ctx, time.Now().Add(-time.Hour), func(k content.Key) error { return errors.New("reported as old") }); err != nil {
		t.Error(err)
	}
}

func TestNothingIsReadableByOthers(t *testing.T) {
	ctx, dir := context.Background(), filepath.Join(t.TempDir(), "store")
	s := open(t, dir)
	data := contenttest.Data(100)
	fp := contenttest.Fingerprint(data)
	s.Write(ctx, "a", fp, 0, bytes.NewReader(data))
	s.Write(ctx, "b", fp, 0, bytes.NewReader(data[:50]))
	files := 0
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s has mode %v", p, info.Mode())
		}
		if !d.IsDir() {
			files++
		}
		return nil
	})
	if err != nil || files != 3 {
		t.Errorf("found %d files, %v; want 3, with the lock", files, err)
	}
}
