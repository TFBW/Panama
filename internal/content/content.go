// Package content defines where file content is kept. It knows nothing about
// channels, accounts or who may see what.
package content

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

// Key names one stored copy of a file: its fingerprint, then a random part.
//
// The random part matters. Suppose a file is being deleted as unwanted just as
// the same content is uploaded again. If both were called by the fingerprint
// alone, the deletion could destroy the new copy. As each copy has its own key,
// deleting one can never affect another, and no locking is needed.
type Key string

// NewKey makes a key for a new copy of the file with the given fingerprint.
func NewKey(fp model.Fingerprint) Key {
	var b [8]byte
	rand.Read(b[:]) // never fails; see crypto/rand
	return Key(fp.String() + "." + hex.EncodeToString(b[:]))
}

// Fingerprint returns the fingerprint a key was made from. It fails if the key
// is malformed, so a key that passes is safe to use as a filename.
func (k Key) Fingerprint() (model.Fingerprint, error) {
	s, random, ok := strings.Cut(string(k), ".")
	if b, err := hex.DecodeString(random); !ok || err != nil || len(b) != 8 || strings.ToLower(random) != random {
		return model.Fingerprint{}, fmt.Errorf("%w: content key %q", model.ErrInvalid, k)
	}
	return model.ParseFingerprint(s)
}

var (
	// ErrIncomplete means the input ended before the file was complete. What
	// arrived is kept, and the upload can be resumed.
	ErrIncomplete = errors.New("upload is incomplete")

	// ErrTooLong means there was more input than the fingerprint declared.
	ErrTooLong = errors.New("content is longer than its fingerprint says")

	// ErrNoSpace means the store is full. What arrived is kept.
	ErrNoSpace = errors.New("not enough free space")

	// ErrSuperseded means a newer attempt at the same upload has taken over.
	ErrSuperseded = errors.New("a newer upload of the same file has taken over")
)

// OffsetError means an upload tried to resume beyond what is held.
type OffsetError struct{ Offset, Held int64 }

func (e *OffsetError) Error() string {
	return fmt.Sprintf("cannot resume at %d: only %d bytes are held", e.Offset, e.Held)
}

// Unfinished is an upload that is not complete.
type Unfinished struct {
	Fingerprint model.Fingerprint
	Held        int64
	Touched     time.Time // when content last arrived
}

// Store keeps file content. Implementations must pass contenttest.Run.
//
// The owner of an upload is any non-empty string. Uploads by different owners
// are separate, even when the content is the same.
type Store interface {
	// Held returns how many bytes of an unfinished upload are held.
	Held(ctx context.Context, owner string, fp model.Fingerprint) (int64, error)

	// Unfinished lists an owner's unfinished uploads, in no particular order.
	Unfinished(ctx context.Context, owner string) ([]Unfinished, error)

	// Write adds content to an upload, starting at offset. Anything already
	// held beyond offset stays until it is written over, because browsers can send
	// a request again by themselves when a connection breaks, from its beginning,
	// and that should not cost what had arrived. It returns how many bytes are now
	// held.
	//
	// When the last byte arrives, the whole file is checked against its
	// fingerprint. If it matches, the file is stored permanently and Write
	// returns its key; by then it must survive a power failure. If not, the
	// upload is discarded and the error is model.ErrMismatch.
	//
	// A key is returned only with a nil error, and an error is returned
	// whenever the file is not complete. After any error except ErrMismatch
	// and ErrTooLong, the upload can be resumed.
	//
	// A second Write for the same upload takes over from the first, which
	// fails with ErrSuperseded at its next write.
	Write(ctx context.Context, owner string, fp model.Fingerprint, offset int64, r io.Reader) (held int64, key Key, err error)

	// Discard abandons an unfinished upload. It is not an error if there is
	// none.
	Discard(ctx context.Context, owner string, fp model.Fingerprint) error

	// Open reads a stored file. A reader already open keeps working even if
	// the file is then deleted.
	Open(ctx context.Context, key Key) (io.ReadSeekCloser, error)

	// Delete removes a stored file. It is not an error if there is none.
	Delete(ctx context.Context, key Key) error

	// Keys calls fn for every file stored before the given time, stopping at
	// the first error.
	Keys(ctx context.Context, before time.Time, fn func(Key) error) error

	// DiscardStale abandons every unfinished upload untouched since the given
	// time, except any still in progress, and returns how many there were.
	DiscardStale(ctx context.Context, before time.Time) (int, error)

	// Space returns how many bytes can still be stored, and how many there
	// would be if the store were empty.
	Space(ctx context.Context) (free, total int64, err error)

	Close() error
}
