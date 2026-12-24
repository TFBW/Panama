// Package fsstore keeps file content in a directory.
//
//	content/{first two hash digits}/{key}   complete files
//	partial/{hash of owner}/{fingerprint}   unfinished uploads
//	lock                                    held while the store is open
//
// All must be on one filesystem, because finishing an upload is a rename.
package fsstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

const bufferSize = 1 << 20

// ErrInUse means another process, or another Store, has the directory open.
var ErrInUse = errors.New("directory is in use by another server")

// Store is a content.Store.
//
// Attempts at the same upload are coordinated in memory, so only one Store may
// use a directory at a time. Two could overwrite each other's work after it had
// been hashed, and store a damaged file as good. A lock prevents it.
type Store struct {
	root string
	lock *os.File

	mu      sync.Mutex
	uploads map[string]*upload // by path of the partial file
}

// upload coordinates attempts at one upload. Whoever is current may touch the
// partial file, and only while holding mu.
type upload struct {
	users   int // guarded by Store.mu
	mu      sync.Mutex
	current *attempt
}

type attempt struct{ _ byte } // not empty, so that every attempt has its own address

var _ content.Store = (*Store)(nil)

// Open prepares a directory for use, creating it if need be.
func Open(root string) (*Store, error) {
	s := &Store{root: root, uploads: map[string]*upload{}}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	if err := s.acquire(); err != nil {
		return nil, err
	}
	if err := s.prepare(); err != nil {
		return nil, errors.Join(err, s.Close())
	}
	return s, nil
}

// acquire takes the lock. The system releases it when the process ends, however
// it ends, so a crash cannot leave the directory locked.
func (s *Store) acquire() error {
	f, err := os.OpenFile(filepath.Join(s.root, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = fmt.Errorf("%w: %s", ErrInUse, s.root)
		}
		return errors.Join(err, f.Close())
	}
	s.lock = f
	return nil
}

// Close releases the directory. No other method may be used afterwards.
func (s *Store) Close() error { return s.lock.Close() }

func (s *Store) prepare() error {
	root := s.root
	// The content directories are all made now, and synced once. If they were
	// made as needed, each upload would have to be sure that its directory,
	// perhaps made by another upload a moment ago, was itself on disk.
	if err := os.MkdirAll(filepath.Join(root, "partial"), 0o700); err != nil {
		return err
	}
	for i := range 256 {
		if err := os.MkdirAll(filepath.Join(root, "content", fmt.Sprintf("%02x", i)), 0o700); err != nil {
			return err
		}
	}
	for _, d := range []string{filepath.Join(root, "content"), root, filepath.Dir(filepath.Clean(root))} {
		if err := syncDir(d); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) ownerDir(owner string) string {
	h := sha256.Sum256([]byte(owner)) // any owner makes a safe name of fixed length
	return filepath.Join(s.root, "partial", hex.EncodeToString(h[:]))
}

func (s *Store) partialPath(owner string, fp model.Fingerprint) string {
	return filepath.Join(s.ownerDir(owner), fp.String())
}

func (s *Store) contentPath(k content.Key) (string, error) {
	fp, err := k.Fingerprint()
	if err != nil {
		return "", err
	}
	return filepath.Join(s.root, "content", fp.Hash[:2], string(k)), nil
}

// use finds or creates the upload for a path. The caller must call the
// returned function when finished with it.
func (s *Store) use(path string) (*upload, func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u := s.uploads[path]
	if u == nil {
		u = &upload{}
		s.uploads[path] = u
	}
	u.users++
	return u, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if u.users--; u.users == 0 {
			delete(s.uploads, path)
		}
	}
}

// do runs fn if a is still the current attempt.
func (u *upload) do(a *attempt, fn func() error) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.current != a {
		return content.ErrSuperseded
	}
	return fn()
}

func (s *Store) Held(_ context.Context, owner string, fp model.Fingerprint) (int64, error) {
	info, err := os.Stat(s.partialPath(owner, fp))
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	} else if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func (s *Store) Unfinished(_ context.Context, owner string) ([]content.Unfinished, error) {
	files, err := os.ReadDir(s.ownerDir(owner))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []content.Unfinished
	for _, f := range files {
		info, err := f.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue // finished since the directory was read
		} else if err != nil {
			return nil, err
		}
		fp, err := model.ParseFingerprint(f.Name())
		if err != nil {
			return nil, err
		}
		out = append(out, content.Unfinished{Fingerprint: fp, Held: info.Size(), Touched: info.ModTime()})
	}
	return out, nil
}

func (s *Store) Space(context.Context) (free, total int64, err error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(s.root, &st); err != nil {
		return 0, 0, err
	}
	size := uint64(st.Bsize)
	return int64(uint64(st.Bavail) * size), int64(uint64(st.Blocks) * size), nil
}

// full reports a full disk as content.ErrNoSpace.
func full(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return fmt.Errorf("%w: %w", content.ErrNoSpace, err)
	}
	return err
}

func (s *Store) Write(ctx context.Context, owner string, fp model.Fingerprint, offset int64, r io.Reader) (int64, content.Key, error) {
	if offset < 0 || offset > fp.Length {
		return 0, "", fmt.Errorf("%w: offset %d is outside the file", model.ErrInvalid, offset)
	}
	path := s.partialPath(owner, fp)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, "", err
	}
	u, done := s.use(path)
	defer done()

	// Take over from any earlier attempt, and go back to the offset.
	a := &attempt{}
	var f *os.File
	u.mu.Lock()
	u.current = a
	held, err := func() (int64, error) {
		var err error
		if f, err = os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600); err != nil {
			return 0, err
		}
		info, err := f.Stat()
		if err != nil {
			return 0, err
		}
		if offset > info.Size() {
			return info.Size(), &content.OffsetError{Offset: offset, Held: info.Size()}
		}
		return offset, f.Truncate(offset)
	}()
	u.mu.Unlock()
	if f != nil {
		defer f.Close()
	}
	if err != nil {
		return held, "", err
	}

	// The hash must cover what earlier attempts wrote.
	h := sha256.New()
	if n, err := io.Copy(h, io.LimitReader(&contextReader{ctx, f}, offset)); err != nil {
		return held, "", err
	} else if n != offset {
		return n, "", content.ErrSuperseded // another attempt has truncated the file
	}

	held, err = s.receive(ctx, u, a, f, h, held, fp.Length, r)
	if errors.Is(err, content.ErrTooLong) {
		return 0, "", errors.Join(err, u.do(a, func() error { return os.Remove(path) }))
	} else if err != nil {
		return held, "", err
	}
	if hex.EncodeToString(h.Sum(nil)) != fp.Hash {
		return 0, "", errors.Join(model.ErrMismatch, u.do(a, func() error { return os.Remove(path) }))
	}

	key, err := s.commit(u, a, f, path, fp)
	return held, key, err
}

// receive copies r to the end of f until length bytes are held.
func (s *Store) receive(ctx context.Context, u *upload, a *attempt, f *os.File, h hash.Hash, held, length int64, r io.Reader) (int64, error) {
	r = &contextReader{ctx, r}
	buf := make([]byte, bufferSize)
	for held < length {
		n, readErr := r.Read(buf[:min(int64(len(buf)), length-held)])
		if n > 0 {
			err := u.do(a, func() error {
				_, err := f.WriteAt(buf[:n], held)
				return full(err)
			})
			if err != nil {
				return held, err
			}
			h.Write(buf[:n])
			held += int64(n)
		}
		if held < length && readErr == io.EOF {
			return held, content.ErrIncomplete
		} else if held < length && readErr != nil {
			return held, fmt.Errorf("%w: %w", content.ErrIncomplete, readErr)
		}
	}
	// Everything expected has arrived. Make sure nothing follows it.
	if n, err := io.ReadFull(r, buf[:1]); n > 0 {
		return held, content.ErrTooLong
	} else if err != io.EOF {
		return held, fmt.Errorf("%w: %w", content.ErrIncomplete, err)
	}
	return held, nil
}

// commit makes a verified upload permanent.
func (s *Store) commit(u *upload, a *attempt, f *os.File, path string, fp model.Fingerprint) (content.Key, error) {
	key := content.NewKey(fp)
	dest, err := s.contentPath(key)
	if err != nil {
		return "", err
	}
	// The content must be on disk before the rename is. Otherwise a power
	// failure could leave a correctly named file with nothing in it.
	if err := f.Sync(); err != nil {
		return "", full(err)
	}
	err = u.do(a, func() error {
		// Keys reports files by age, so that a file which has only just been
		// stored is not mistaken for one that was abandoned. The last write
		// may have been long ago. Linux has already updated the time, when
		// Write truncated the file, but not every system promises to.
		now := time.Now()
		if err := os.Chtimes(path, now, now); err != nil {
			return err
		}
		return os.Rename(path, dest)
	})
	if err != nil {
		return "", err
	}
	if err := syncDir(filepath.Dir(dest)); err != nil {
		return "", err
	}
	return key, nil
}

func (s *Store) Discard(_ context.Context, owner string, fp model.Fingerprint) error {
	path := s.partialPath(owner, fp)
	u, done := s.use(path)
	defer done()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.current = nil // stop any attempt in progress
	return ignoreMissing(os.Remove(path))
}

func (s *Store) Open(_ context.Context, k content.Key) (io.ReadSeekCloser, error) {
	path, err := s.contentPath(k)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("%w: content %s", model.ErrNotFound, k)
	} else if err != nil {
		return nil, err
	}
	return f, nil
}

func (s *Store) Delete(_ context.Context, k content.Key) error {
	path, err := s.contentPath(k)
	if err != nil {
		return err
	}
	return ignoreMissing(os.Remove(path))
}

func (s *Store) Keys(ctx context.Context, before time.Time, fn func(content.Key) error) error {
	return s.walk(ctx, "content", before, func(path string) error { return fn(content.Key(filepath.Base(path))) })
}

func (s *Store) DiscardStale(ctx context.Context, before time.Time) (int, error) {
	n := 0
	err := s.walk(ctx, "partial", before, func(path string) error {
		u, done := s.use(path)
		defer done()
		u.mu.Lock()
		defer u.mu.Unlock()
		s.mu.Lock()
		busy := u.users > 1
		s.mu.Unlock()
		if busy {
			return nil
		}
		// It may have been written to, or finished, since walk looked.
		info, err := os.Stat(path)
		if errors.Is(err, fs.ErrNotExist) || err == nil && !info.ModTime().Before(before) {
			return nil
		} else if err != nil {
			return err
		}
		if err := os.Remove(path); err != nil {
			return err
		}
		n++
		return nil
	})
	return n, err
}

// walk calls fn for each file two levels below dir last modified before the
// given time.
func (s *Store) walk(ctx context.Context, dir string, before time.Time, fn func(path string) error) error {
	dirs, err := os.ReadDir(filepath.Join(s.root, dir))
	if err != nil {
		return err
	}
	for _, d := range dirs {
		files, err := os.ReadDir(filepath.Join(s.root, dir, d.Name()))
		if err != nil {
			return err
		}
		for _, f := range files {
			if err := ctx.Err(); err != nil {
				return err
			}
			info, err := f.Info()
			if errors.Is(err, fs.ErrNotExist) {
				continue // finished or deleted since the directory was read
			} else if err != nil {
				return err
			}
			if info.ModTime().Before(before) {
				if err := fn(filepath.Join(s.root, dir, d.Name(), f.Name())); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// contextReader stops reading when its context ends.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

func syncDir(path string) error {
	d, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

func ignoreMissing(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}
