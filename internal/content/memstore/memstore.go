// Package memstore keeps file content in memory. It exists for testing, and as
// a check that the content.Store interface does not assume a filesystem.
package memstore

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

type uploadID struct {
	owner string
	fp    model.Fingerprint
}

type partial struct {
	data    []byte
	touched time.Time
	attempt int // identifies the attempt in charge
	active  int // attempts in progress
}

type stored struct {
	data []byte
	at   time.Time
}

// Store is a content.Store.
type Store struct {
	mu       sync.Mutex
	partials map[uploadID]*partial
	files    map[content.Key]stored
	attempts int
}

var _ content.Store = (*Store)(nil)

// New returns an empty store.
func New() *Store {
	return &Store{partials: map[uploadID]*partial{}, files: map[content.Key]stored{}}
}

func (s *Store) Close() error { return nil }

// Space claims a terabyte, none of it ever used.
func (s *Store) Space(context.Context) (free, total int64, err error) { return 1 << 40, 1 << 40, nil }

func (s *Store) Unfinished(_ context.Context, owner string) ([]content.Unfinished, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []content.Unfinished
	for id, p := range s.partials {
		if id.owner == owner {
			out = append(out, content.Unfinished{Fingerprint: id.fp, Held: int64(len(p.data)), Touched: p.touched})
		}
	}
	return out, nil
}

func (s *Store) Held(_ context.Context, owner string, fp model.Fingerprint) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.partials[uploadID{owner, fp}]; p != nil {
		return int64(len(p.data)), nil
	}
	return 0, nil
}

func (s *Store) Write(ctx context.Context, owner string, fp model.Fingerprint, offset int64, r io.Reader) (int64, content.Key, error) {
	if offset < 0 || offset > fp.Length {
		return 0, "", fmt.Errorf("%w: offset %d is outside the file", model.ErrInvalid, offset)
	}
	id := uploadID{owner, fp}

	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.partials[id]
	if p == nil {
		p = &partial{}
		s.partials[id] = p
	}
	s.attempts++
	me := s.attempts
	p.attempt = me
	p.touched = time.Now()
	if held := int64(len(p.data)); offset > held {
		return held, "", &content.OffsetError{Offset: offset, Held: held}
	}
	p.active++
	defer func() { p.active-- }()

	buf := make([]byte, 64<<10)
	for held := offset; ; {
		s.mu.Unlock()
		n, err := 0, ctx.Err()
		if err == nil {
			n, err = r.Read(buf)
		}
		s.mu.Lock()
		if s.partials[id] != p || p.attempt != me {
			return held, "", content.ErrSuperseded
		}
		if held+int64(n) > fp.Length { // what was there is never longer
			delete(s.partials, id)
			return 0, "", content.ErrTooLong
		}
		if beyond := held + int64(n) - int64(len(p.data)); beyond > 0 {
			p.data = append(p.data, make([]byte, beyond)...)
		}
		copy(p.data[held:], buf[:n])
		p.touched = time.Now()
		held += int64(n)
		if err == io.EOF && held == fp.Length {
			break
		} else if err == io.EOF {
			return int64(len(p.data)), "", content.ErrIncomplete
		} else if err != nil {
			return int64(len(p.data)), "", fmt.Errorf("%w: %w", content.ErrIncomplete, err)
		}
	}
	delete(s.partials, id)
	if h := sha256.Sum256(p.data); hex.EncodeToString(h[:]) != fp.Hash {
		return 0, "", model.ErrMismatch
	}
	key := content.NewKey(fp)
	s.files[key] = stored{p.data, time.Now()}
	return fp.Length, key, nil
}

func (s *Store) Discard(_ context.Context, owner string, fp model.Fingerprint) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.partials, uploadID{owner, fp})
	return nil
}

type reader struct{ *bytes.Reader }

func (reader) Close() error { return nil }

func (s *Store) Open(_ context.Context, k content.Key) (io.ReadSeekCloser, error) {
	if _, err := k.Fingerprint(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, ok := s.files[k]
	if !ok {
		return nil, fmt.Errorf("%w: content %s", model.ErrNotFound, k)
	}
	return reader{bytes.NewReader(f.data)}, nil
}

func (s *Store) Delete(_ context.Context, k content.Key) error {
	if _, err := k.Fingerprint(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, k)
	return nil
}

func (s *Store) Keys(ctx context.Context, before time.Time, fn func(content.Key) error) error {
	s.mu.Lock()
	var keys []content.Key
	for k, f := range s.files {
		if f.at.Before(before) {
			keys = append(keys, k)
		}
	}
	s.mu.Unlock() // fn may call back into the store
	for _, k := range keys {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := fn(k); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DiscardStale(_ context.Context, before time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for id, p := range s.partials {
		if p.active == 0 && p.touched.Before(before) {
			delete(s.partials, id)
			n++
		}
	}
	return n, nil
}
