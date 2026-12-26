// Package contenttest checks that an implementation of content.Store behaves
// as the interface promises.
package contenttest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Fingerprint works out the fingerprint of some data.
func Fingerprint(data []byte) model.Fingerprint {
	h := sha256.Sum256(data)
	return model.Fingerprint{Algorithm: model.SHA256, Hash: hex.EncodeToString(h[:]), Length: int64(len(data))}
}

// Data returns n bytes that are different every time.
func Data(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rand.Uint32())
	}
	return b
}

const owner = "isp-ops/site1"

var ctx = context.Background()

// Run tests the stores that open returns. Each call must give an empty one.
func Run(t *testing.T, open func(t *testing.T) content.Store) {
	for _, c := range []struct {
		name string
		fn   func(*testing.T, content.Store)
	}{
		{"StoreAndOpen", storeAndOpen},
		{"Resume", resume},
		{"ReadFailure", readFailure},
		{"FinishWithNothingLeft", finishWithNothingLeft},
		{"RestartFromEarlier", restartFromEarlier},
		{"Overwrite", overwrite},
		{"BadOffset", badOffset},
		{"Mismatch", mismatch},
		{"DamagedPartial", damagedPartial},
		{"TooLong", tooLong},
		{"Cancelled", cancelled},
		{"OwnersAreSeparate", ownersAreSeparate},
		{"CopiesAreSeparate", copiesAreSeparate},
		{"Takeover", takeover},
		{"ManyTakeovers", manyTakeovers},
		{"Discard", discard},
		{"DiscardDuringWrite", discardDuringWrite},
		{"DeleteWhileOpen", deleteWhileOpen},
		{"MalformedKeys", malformedKeys},
		{"Keys", keys},
		{"DiscardStale", discardStale},
		{"Unfinished", unfinished},
		{"Space", space},
	} {
		t.Run(c.name, func(t *testing.T) { c.fn(t, open(t)) })
	}
}

func write(t *testing.T, s content.Store, who string, fp model.Fingerprint, offset int, data []byte) content.Key {
	t.Helper()
	held, key, err := s.Write(ctx, who, fp, int64(offset), bytes.NewReader(data))
	if err != nil || key == "" || held != fp.Length {
		t.Fatalf("Write = %d, %q, %v; want %d, a key, nil", held, key, err, fp.Length)
	}
	return key
}

// partly writes data that is expected to leave the upload unfinished.
func partly(t *testing.T, s content.Store, who string, fp model.Fingerprint, offset int, data []byte) {
	t.Helper()
	held, key, err := s.Write(ctx, who, fp, int64(offset), bytes.NewReader(data))
	if !errors.Is(err, content.ErrIncomplete) || key != "" || held != int64(offset+len(data)) {
		t.Fatalf("Write = %d, %q, %v; want %d, no key, ErrIncomplete", held, key, err, offset+len(data))
	}
	wantHeld(t, s, who, fp, offset+len(data))
}

func wantHeld(t *testing.T, s content.Store, who string, fp model.Fingerprint, want int) {
	t.Helper()
	if held, err := s.Held(ctx, who, fp); err != nil || held != int64(want) {
		t.Fatalf("Held = %d, %v; want %d", held, err, want)
	}
}

func wantContent(t *testing.T, s content.Store, k content.Key, want []byte) {
	t.Helper()
	r, err := s.Open(ctx, k)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("read %d bytes, %v; want the %d that were stored", len(got), err, len(want))
	}
}

func allKeys(t *testing.T, s content.Store, before time.Time) []content.Key {
	t.Helper()
	var ks []content.Key
	if err := s.Keys(ctx, before, func(k content.Key) error { ks = append(ks, k); return nil }); err != nil {
		t.Fatal(err)
	}
	return ks
}

func later() time.Time { return time.Now().Add(time.Hour) }

func storeAndOpen(t *testing.T, s content.Store) {
	for _, n := range []int{0, 1, 1<<20 - 1, 1 << 20, 1<<20 + 1, 3<<20 + 7} {
		data := Data(n)
		fp := Fingerprint(data)
		key := write(t, s, owner, fp, 0, data)
		if got, err := key.Fingerprint(); err != nil || got != fp {
			t.Errorf("key %q gives fingerprint %v, %v", key, got, err)
		}
		wantContent(t, s, key, data)
		wantHeld(t, s, owner, fp, 0) // finished, so no longer an upload
	}
	// Reads need not start at the beginning.
	data := Data(1000)
	r, err := s.Open(ctx, write(t, s, owner, Fingerprint(data), 0, data))
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if _, err := r.Seek(900, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data[900:]) {
		t.Errorf("after seeking, read %d bytes, %v", len(got), err)
	}
}

func resume(t *testing.T, s content.Store) {
	data := Data(3 << 20)
	fp := Fingerprint(data)
	wantHeld(t, s, owner, fp, 0)
	partly(t, s, owner, fp, 0, data[:1_000_000])
	partly(t, s, owner, fp, 1_000_000, data[1_000_000:2_500_000])
	partly(t, s, owner, fp, 2_500_000, nil)
	wantContent(t, s, write(t, s, owner, fp, 2_500_000, data[2_500_000:]), data)
}

func readFailure(t *testing.T, s content.Store) {
	data := Data(2 << 20)
	fp := Fingerprint(data)
	lost := errors.New("connection lost")
	// What arrived before the connection was lost is kept.
	r := io.MultiReader(bytes.NewReader(data[:1_500_000]), iotest.ErrReader(lost))
	held, key, err := s.Write(ctx, owner, fp, 0, r)
	if held != 1_500_000 || key != "" || !errors.Is(err, lost) || !errors.Is(err, content.ErrIncomplete) {
		t.Fatalf("Write = %d, %q, %v", held, key, err)
	}
	wantContent(t, s, write(t, s, owner, fp, 1_500_000, data[1_500_000:]), data)

	// A failure in place of a clean ending means the file is not accepted,
	// even though every byte seems to be there. It can still be finished.
	r = io.MultiReader(bytes.NewReader(data), iotest.ErrReader(lost))
	if held, key, err = s.Write(ctx, owner, fp, 0, r); held != fp.Length || key != "" || !errors.Is(err, lost) {
		t.Fatalf("Write = %d, %q, %v", held, key, err)
	}
	wantContent(t, s, write(t, s, owner, fp, len(data), nil), data)
}

// A crash can leave an upload with all its content but not yet checked. The
// client is told that everything is held, so it sends nothing more.
func finishWithNothingLeft(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	r := io.MultiReader(bytes.NewReader(data), iotest.ErrReader(io.ErrUnexpectedEOF))
	if _, _, err := s.Write(ctx, owner, fp, 0, r); err == nil {
		t.Fatal("no error")
	}
	wantHeld(t, s, owner, fp, 5000)
	wantContent(t, s, write(t, s, owner, fp, 5000, nil), data)
}

func restartFromEarlier(t *testing.T, s content.Store) {
	data := Data(10_000)
	fp := Fingerprint(data)
	partly(t, s, owner, fp, 0, data[:8000])
	// None of these gets as far as the first, and that loses nothing.
	for _, r := range [][2]int{{3000, 4000}, {0, 100}, {8000, 8000}, {0, 0}} {
		held, key, err := s.Write(ctx, owner, fp, int64(r[0]), bytes.NewReader(data[r[0]:r[1]]))
		if held != 8000 || key != "" || !errors.Is(err, content.ErrIncomplete) {
			t.Errorf("from %d to %d: %d, %q, %v", r[0], r[1], held, key, err)
		}
		wantHeld(t, s, owner, fp, 8000)
	}
	wantContent(t, s, write(t, s, owner, fp, 8000, data[8000:]), data)

	// From the middle to the end is also well.
	partly(t, s, "another", fp, 0, data[:8000])
	wantContent(t, s, write(t, s, "another", fp, 5000, data[5000:]), data)
}

// overwrite starts again from the beginning after something wrong was sent.
func overwrite(t *testing.T, s content.Store) {
	data := Data(200_000)
	fp := Fingerprint(data)
	partly(t, s, owner, fp, 0, make([]byte, 150_000))
	wantContent(t, s, write(t, s, owner, fp, 0, data), data)
	wantHeld(t, s, owner, fp, 0)
}

func badOffset(t *testing.T, s content.Store) {
	data := Data(1000)
	fp := Fingerprint(data)
	partly(t, s, owner, fp, 0, data[:400])
	var oe *content.OffsetError
	if _, key, err := s.Write(ctx, owner, fp, 401, bytes.NewReader(data[401:])); key != "" || !errors.As(err, &oe) || oe.Held != 400 {
		t.Errorf("beyond what is held: %v", err)
	}
	for _, offset := range []int64{-1, 1001} {
		if _, key, err := s.Write(ctx, owner, fp, offset, bytes.NewReader(nil)); key != "" || !errors.Is(err, model.ErrInvalid) {
			t.Errorf("offset %d: %v", offset, err)
		}
	}
	wantHeld(t, s, owner, fp, 400) // nothing was lost
}

func mismatch(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	wrong := slices.Clone(data)
	wrong[4999] ^= 1
	if _, key, err := s.Write(ctx, owner, fp, 0, bytes.NewReader(wrong)); key != "" || !errors.Is(err, model.ErrMismatch) {
		t.Fatalf("Write = %q, %v; want ErrMismatch", key, err)
	}
	wantHeld(t, s, owner, fp, 0)
	if ks := allKeys(t, s, later()); len(ks) != 0 {
		t.Errorf("stored %v", ks)
	}
	wantContent(t, s, write(t, s, owner, fp, 0, data), data)
}

func damagedPartial(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	partly(t, s, owner, fp, 0, make([]byte, 3000)) // not what the file really starts with
	if _, key, err := s.Write(ctx, owner, fp, 3000, bytes.NewReader(data[3000:])); key != "" || !errors.Is(err, model.ErrMismatch) {
		t.Fatalf("Write = %q, %v; want ErrMismatch", key, err)
	}
	wantHeld(t, s, owner, fp, 0)
}

func tooLong(t *testing.T, s content.Store) {
	for _, n := range []int{0, 1000, 1 << 20} {
		data := Data(n)
		fp := Fingerprint(data)
		if _, key, err := s.Write(ctx, owner, fp, 0, bytes.NewReader(append(slices.Clone(data), 'x'))); key != "" || !errors.Is(err, content.ErrTooLong) {
			t.Errorf("length %d: Write = %q, %v; want ErrTooLong", n, key, err)
		}
		wantHeld(t, s, owner, fp, 0)
	}
}

func cancelled(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	partly(t, s, owner, fp, 0, data[:2000])
	c, cancel := context.WithCancel(ctx)
	cancel()
	if _, key, err := s.Write(c, owner, fp, 2000, bytes.NewReader(data[2000:])); key != "" || !errors.Is(err, context.Canceled) {
		t.Fatalf("Write = %q, %v; want context.Canceled", key, err)
	}
	wantHeld(t, s, owner, fp, 2000)
}

func ownersAreSeparate(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	// Awkward owners must neither escape the store nor collide.
	owners := []string{"a/b", "a-b", "a", "../../x", "..", "/", "A/B", "a/b/"}
	for i, who := range owners {
		partly(t, s, who, fp, 0, data[:100+i])
	}
	for i, who := range owners {
		wantHeld(t, s, who, fp, 100+i)
	}
	wantContent(t, s, write(t, s, "a/b", fp, 100, data[100:]), data)
	wantHeld(t, s, "a-b", fp, 101)
}

func copiesAreSeparate(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	k1 := write(t, s, owner, fp, 0, data)
	k2 := write(t, s, owner, fp, 0, data)
	if k1 == k2 {
		t.Fatal("two copies have the same key")
	}
	if err := s.Delete(ctx, k1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(ctx, k1); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("Open of a deleted file = %v, want ErrNotFound", err)
	}
	wantContent(t, s, k2, data)
	if err := s.Delete(ctx, k1); err != nil {
		t.Errorf("deleting again: %v", err)
	}
}

// stalled gives some data, then waits to be released before giving the rest.
type stalled struct {
	first, rest io.Reader
	reached     chan struct{}
	release     chan struct{}
	once        sync.Once
}

func newStalled(first, rest []byte) *stalled {
	return &stalled{first: bytes.NewReader(first), rest: bytes.NewReader(rest), reached: make(chan struct{}), release: make(chan struct{})}
}

func (s *stalled) Read(p []byte) (int, error) {
	if n, err := s.first.Read(p); err == nil {
		return n, nil
	}
	s.once.Do(func() { close(s.reached) })
	<-s.release
	return s.rest.Read(p)
}

// A client whose connection has died may try again before the server has
// noticed. The dead attempt must not block or corrupt the new one.
func takeover(t *testing.T, s content.Store) {
	data := Data(3 << 20)
	fp := Fingerprint(data)
	r := newStalled(data[:2<<20], make([]byte, 1<<20))
	result := make(chan error)
	go func() {
		_, key, err := s.Write(ctx, owner, fp, 0, r)
		if key != "" {
			err = errors.New("the old attempt stored a file")
		}
		result <- err
	}()
	<-r.reached
	held, err := s.Held(ctx, owner, fp)
	if err != nil || held != 2<<20 {
		t.Fatalf("Held = %d, %v", held, err)
	}
	partly(t, s, owner, fp, 2<<20, data[2<<20:2<<20+1000])
	close(r.release)
	if err := <-result; !errors.Is(err, content.ErrSuperseded) {
		t.Errorf("old attempt: %v, want ErrSuperseded", err)
	}
	wantHeld(t, s, owner, fp, 2<<20+1000)
	wantContent(t, s, write(t, s, owner, fp, 2<<20+1000, data[2<<20+1000:]), data)
}

func manyTakeovers(t *testing.T, s content.Store) {
	data := Data(4 << 20)
	fp := Fingerprint(data)
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 10 {
				_, key, err := s.Write(ctx, owner, fp, 0, bytes.NewReader(data))
				switch {
				case err == nil:
					r, err := s.Open(ctx, key)
					if err != nil {
						t.Errorf("Open: %v", err)
						return
					}
					got, err := io.ReadAll(r)
					r.Close()
					if err != nil || !bytes.Equal(got, data) {
						t.Errorf("stored file is wrong: %d bytes, %v", len(got), err)
					}
				case errors.Is(err, content.ErrSuperseded):
				default:
					t.Errorf("Write: %v", err)
				}
			}
		})
	}
	wg.Wait()
	wantContent(t, s, write(t, s, owner, fp, 0, data), data)
}

func discard(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	partly(t, s, owner, fp, 0, data[:2000])
	for range 2 { // the second time there is nothing to discard
		if err := s.Discard(ctx, owner, fp); err != nil {
			t.Fatal(err)
		}
		wantHeld(t, s, owner, fp, 0)
	}
}

func discardDuringWrite(t *testing.T, s content.Store) {
	data := Data(5000)
	fp := Fingerprint(data)
	r := newStalled(data[:2000], data[2000:])
	result := make(chan error)
	go func() { _, _, err := s.Write(ctx, owner, fp, 0, r); result <- err }()
	<-r.reached
	if err := s.Discard(ctx, owner, fp); err != nil {
		t.Fatal(err)
	}
	close(r.release)
	if err := <-result; !errors.Is(err, content.ErrSuperseded) {
		t.Errorf("Write = %v, want ErrSuperseded", err)
	}
	wantHeld(t, s, owner, fp, 0)
	if ks := allKeys(t, s, later()); len(ks) != 0 {
		t.Errorf("stored %v", ks)
	}
}

func deleteWhileOpen(t *testing.T, s content.Store) {
	data := Data(3 << 20)
	key := write(t, s, owner, Fingerprint(data), 0, data)
	r, err := s.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if err := s.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(r); err != nil || !bytes.Equal(got, data) {
		t.Errorf("read %d bytes, %v", len(got), err)
	}
}

func malformedKeys(t *testing.T, s content.Store) {
	good := string(content.NewKey(Fingerprint(nil)))
	for _, k := range []string{"", "x", good + "/", "../" + good, good[:len(good)-1], good + "0", good[:len(good)-1] + "G", good[:len(good)-1] + "A"} {
		if _, err := s.Open(ctx, content.Key(k)); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("Open(%q) = %v, want ErrInvalid", k, err)
		}
		if err := s.Delete(ctx, content.Key(k)); !errors.Is(err, model.ErrInvalid) {
			t.Errorf("Delete(%q) = %v, want ErrInvalid", k, err)
		}
	}
	if _, err := s.Open(ctx, content.Key(good)); !errors.Is(err, model.ErrNotFound) {
		t.Errorf("Open of a key never stored = %v, want ErrNotFound", err)
	}
}

func keys(t *testing.T, s content.Store) {
	var want []content.Key
	for range 5 {
		data := Data(100)
		want = append(want, write(t, s, owner, Fingerprint(data), 0, data))
	}
	unfinished := Data(100)
	partly(t, s, owner, Fingerprint(unfinished), 0, unfinished[:50])
	got := allKeys(t, s, later())
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("Keys gave %v, want %v", got, want)
	}
	if ks := allKeys(t, s, time.Now().Add(-time.Hour)); len(ks) != 0 {
		t.Errorf("Keys from before they were stored: %v", ks)
	}
	stop := errors.New("stop")
	n := 0
	if err := s.Keys(ctx, later(), func(content.Key) error { n++; return stop }); !errors.Is(err, stop) || n != 1 {
		t.Errorf("Keys = %v after %d calls, want to stop at the first error", err, n)
	}
	// Deleting while listing is what the caller usually wants to do.
	if err := s.Keys(ctx, later(), func(k content.Key) error { return s.Delete(ctx, k) }); err != nil {
		t.Error(err)
	}
	if ks := allKeys(t, s, later()); len(ks) != 0 {
		t.Errorf("left after deleting: %v", ks)
	}
}

func discardStale(t *testing.T, s content.Store) {
	idle, busy := Data(5000), Data(5000)
	idleFP, busyFP := Fingerprint(idle), Fingerprint(busy)
	partly(t, s, owner, idleFP, 0, idle[:2000])
	r := newStalled(busy[:2000], busy[2000:])
	result := make(chan error)
	go func() { _, _, err := s.Write(ctx, owner, busyFP, 0, r); result <- err }()
	<-r.reached
	if n, err := s.DiscardStale(ctx, time.Now().Add(-time.Hour)); n != 0 || err != nil {
		t.Errorf("DiscardStale = %d, %v; nothing is that old", n, err)
	}
	if n, err := s.DiscardStale(ctx, later()); n != 1 || err != nil {
		t.Errorf("DiscardStale = %d, %v; want 1", n, err)
	}
	wantHeld(t, s, owner, idleFP, 0)
	close(r.release)
	if err := <-result; err != nil {
		t.Errorf("upload in progress was disturbed: %v", err)
	}
}

func unfinished(t *testing.T, s content.Store) {
	a, b := Data(500), Data(600)
	fa, fb := Fingerprint(a), Fingerprint(b)
	start := time.Now().Add(-time.Second) // some filesystems keep coarse times
	partly(t, s, owner, fa, 0, a[:100])
	partly(t, s, owner, fb, 0, b[:200])
	partly(t, s, "someone/else", fa, 0, a[:300])
	list := func() map[model.Fingerprint]int64 {
		us, err := s.Unfinished(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		m := map[model.Fingerprint]int64{}
		for _, u := range us {
			m[u.Fingerprint] = u.Held
			if u.Touched.Before(start) || u.Touched.After(time.Now().Add(time.Second)) {
				t.Errorf("touched at %v", u.Touched)
			}
		}
		return m
	}
	if m := list(); len(m) != 2 || m[fa] != 100 || m[fb] != 200 {
		t.Errorf("Unfinished = %v", m)
	}
	write(t, s, owner, fa, 100, a[100:])
	if m := list(); len(m) != 1 || m[fb] != 200 {
		t.Errorf("after finishing one, Unfinished = %v", m)
	}
	if us, err := s.Unfinished(ctx, "nobody"); err != nil || len(us) != 0 {
		t.Errorf("for an unknown owner: %v, %v", us, err)
	}
}

func space(t *testing.T, s content.Store) {
	if free, total, err := s.Space(ctx); err != nil || free <= 0 || total < free {
		t.Errorf("Space = %d, %d, %v", free, total, err)
	}
}
