package core_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/content/fsstore"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// TestCrash runs a server's worth of work in another process, kills it without
// warning, and checks what is left. It does so repeatedly on the same data.
//
// This shows that nothing depends on a clean exit. It cannot show that data
// survives a power failure, because the operating system lives on and still
// writes out whatever it was given.
const crashDir = "PANAMA_CRASH_TEST_DIR"

func openStorage(dir string) (*core.Storage, func() error, error) {
	files, err := fsstore.Open(filepath.Join(dir, "files"))
	if err != nil {
		return nil, nil, err
	}
	cat, err := sqlite.Open(ctx, filepath.Join(dir, "panama.db"))
	if err != nil {
		return nil, nil, errors.Join(err, files.Close())
	}
	settings := core.Settings{StagingLife: time.Hour, OrphanLife: 2 * time.Second}
	return &core.Storage{Content: files, Catalogue: cat, Settings: settings, Now: time.Now},
		func() error { return errors.Join(cat.Close(), files.Close()) }, nil
}

func TestMain(m *testing.M) {
	if dir := os.Getenv(crashDir); dir != "" {
		if err := work(dir); err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// work never finishes. It reports each thing once it is certain of it:
//
//	published {message in logs} {message in audit}
//	acknowledged {message in logs}
func work(dir string) error {
	s, _, err := openStorage(dir)
	if err != nil {
		return err
	}
	fmt.Println("started")
	failed := make(chan error)
	var mu sync.Mutex
	say := func(args ...any) { mu.Lock(); defer mu.Unlock(); fmt.Println(args...) }
	loop := func(fn func() error) {
		for {
			if err := fn(); err != nil {
				failed <- err
			}
		}
	}
	for _, by := range []model.AccountRef{site, other} {
		for range 3 {
			go loop(func() error { return cycle(s, by, say) })
		}
	}
	go loop(func() error { _, err := s.Tidy(ctx); return err })
	go loop(func() error {
		ps, err := s.Catalogue.Pending(ctx, reader, archive(logs), "", 1)
		if err != nil || len(ps) == 0 || rand.IntN(3) > 0 {
			return err
		}
		if err := s.Catalogue.Acknowledge(ctx, reader, archive(logs), ps[0].Message, ps[0].Fingerprint, time.Now()); err != nil {
			return err
		}
		say("acknowledged", ps[0].Message)
		return nil
	})
	return <-failed
}

// common is content that every account keeps uploading.
var common = bytes.Repeat([]byte("frobnicator\n"), 10_000)

func cycle(s *core.Storage, by model.AccountRef, say func(...any)) error {
	data := common
	if rand.IntN(4) > 0 {
		data = contenttest.Data(rand.IntN(300_000))
	}
	fp := contenttest.Fingerprint(data)
	cut := rand.IntN(len(data) + 1)
	// An upload in two parts. Others using the same account may take over an
	// upload of the common content, or publish or discard it first.
	_, err := s.Upload(ctx, by, fp, "", 0, bytes.NewReader(data[:cut]))
	if errors.Is(err, content.ErrIncomplete) {
		_, err = s.Upload(ctx, by, fp, "", int64(cut), bytes.NewReader(data[cut:]))
	}
	var offset *content.OffsetError
	if errors.Is(err, content.ErrSuperseded) || errors.Is(err, content.ErrIncomplete) || errors.As(err, &offset) {
		return nil
	} else if err != nil {
		return err
	}
	if rand.IntN(4) == 0 {
		err = s.Catalogue.Unstage(ctx, by, fp)
	} else {
		now := time.Now()
		var p catalogue.Publication
		p, err = s.Catalogue.Publish(ctx, catalogue.PublishRequest{Account: by, Fingerprint: fp, At: now, RememberUntil: now.Add(time.Second),
			Targets: []catalogue.Target{{Channel: logs}, {Channel: audit}}})
		if err == nil {
			say("published", p.Messages[0].Message, p.Messages[1].Message)
		}
	}
	if errors.Is(err, model.ErrNotFound) && bytes.Equal(data, common) {
		return nil
	}
	return err
}

func TestCrash(t *testing.T) {
	rounds := 25
	if testing.Short() {
		rounds = 3
	}
	dir := t.TempDir()
	s, closeStorage, err := openStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(setUp(s.Catalogue), closeStorage()); err != nil {
		t.Fatal(err)
	}
	published, acknowledged := map[string]string{}, map[string]bool{}
	var orphans, partials int
	for range rounds {
		runAndKill(t, dir, published, acknowledged)
		o, p := inspect(t, dir, published, acknowledged)
		orphans += o
		partials += p
		if t.Failed() {
			return
		}
	}
	t.Logf("%d rounds: %d publications and %d acknowledgements survived; found %d orphans and %d unfinished uploads", rounds, len(published), len(acknowledged), orphans, partials)
	if len(published) == 0 || len(acknowledged) == 0 {
		t.Error("too little happened for this to show anything")
	}
}

func runAndKill(t *testing.T, dir string, published map[string]string, acknowledged map[string]bool) {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), crashDir+"="+dir)
	cmd.Stderr = os.Stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(out)
	var timer *time.Timer
	for {
		line, err := lines.ReadString('\n')
		if err != nil {
			break // killed; a line cut short was never fully reported
		}
		switch f := strings.Fields(line); f[0] {
		case "started":
			timer = time.AfterFunc(time.Duration(50+rand.IntN(400))*time.Millisecond, func() { cmd.Process.Kill() })
		case "published":
			published[f[1]] = f[2]
		case "acknowledged":
			acknowledged[f[1]] = true
		default:
			t.Errorf("worker: %s", line)
		}
	}
	if timer != nil {
		timer.Stop()
	}
	cmd.Wait()
}

// inspect opens what a crash left behind and checks it against what was
// reported. It returns how many orphans and unfinished uploads there were.
func inspect(t *testing.T, dir string, published map[string]string, acknowledged map[string]bool) (int, int) {
	t.Helper()
	s, closeStorage, err := openStorage(dir)
	if err != nil {
		t.Fatalf("cannot reopen after a crash: %v", err)
	}
	defer closeStorage()

	owed := map[model.ChannelRef]map[string]catalogue.Pending{}
	checked := map[content.Key]bool{}
	for _, ch := range []model.ChannelRef{logs, audit} {
		owed[ch] = map[string]catalogue.Pending{}
		ps, err := s.Catalogue.Pending(ctx, reader, archive(ch), "", 1_000_000)
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range ps {
			owed[ch][p.Message] = p
			if !checked[p.Content] {
				checked[p.Content] = true
				if err := checkContent(ctx, s, p); err != nil {
					t.Errorf("message %s: %v", p.Message, err)
				}
			}
		}
	}
	for l, a := range published {
		if _, ok := owed[audit][a]; !ok {
			t.Errorf("message %s was reported published, but is gone from audit", a)
		}
		// The worker may have acknowledged a message and been killed before
		// saying so, so it is only an error if one comes back.
		if _, ok := owed[logs][l]; ok && acknowledged[l] {
			t.Errorf("message %s was acknowledged, but is still owed", l)
		}
	}
	// Every publication went to both channels. Nothing in audit is ever
	// acknowledged, so it can be no shorter than what is left in logs.
	names := map[string]int{}
	for _, p := range owed[audit] {
		names[p.Fingerprint.String()]++
	}
	for _, p := range owed[logs] {
		if names[p.Fingerprint.String()]--; names[p.Fingerprint.String()] < 0 {
			t.Errorf("message %s is in logs but not in audit", p.Message)
		}
	}

	// Now tidy up, as if much later, and expect nothing to be left over.
	s.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	tidied, err := s.Tidy(ctx)
	if err != nil {
		t.Error(err)
	}
	if n := countFiles(t, s); n != len(checked) {
		// Content whose every delivery in logs is acknowledged is still in
		// audit, so checked covers everything that should exist.
		t.Errorf("%d files are stored, but %d are needed", n, len(checked))
	}
	return tidied.Orphans, tidied.Unfinished
}

func checkContent(ctx context.Context, s *core.Storage, p catalogue.Pending) error {
	f, err := s.Content.Open(ctx, p.Content)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if n, err := io.Copy(h, f); err != nil {
		return err
	} else if n != p.Fingerprint.Length || hex.EncodeToString(h.Sum(nil)) != p.Fingerprint.Hash {
		return errors.New("content is damaged")
	}
	return nil
}
