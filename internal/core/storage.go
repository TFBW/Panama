// Package core holds Panama's rules. It depends on the interfaces of the
// content store and the catalogue, and never on a particular implementation.
package core

import (
	"context"
	"io"
	"math"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Storage keeps the content store and the catalogue in step.
//
// No transaction can cover both, so the order of events matters. The rule is
// that the catalogue never refers to content that does not exist:
//
//   - Content is stored before the catalogue is told of it.
//   - Content is deleted after the catalogue has forgotten it.
//
// A crash between the two steps leaves content that the catalogue does not
// know of. That is harmless, and Tidy removes it.
type Storage struct {
	Content   content.Store
	Catalogue catalogue.Catalogue
	Settings  Settings
	Now       func() time.Time     // time.Now, unless testing
	Running   func() time.Duration // for testing; nil to use the real thing

	// Reclaimed, if not nil, is told what was removed to make room.
	Reclaimed func(catalogue.Removed)

	// Damaged, if not nil, is told of content that is damaged, and how.
	Damaged func(content.Key, error)

	// ClockEvent, if not nil, is told when the clock jumps, and when that is over.
	ClockEvent func(catalogue.Event)

	clock      clock
	reclaiming sync.Mutex
	arrivals   signal // set off by each publication
	arriving   uploads
	seen       sightings
}

// Settings are the limits that Storage applies.
type Settings struct {
	// StagingLife is how long unpublished and unfinished uploads are kept.
	StagingLife time.Duration

	// OrphanLife is how long content may exist without the catalogue knowing
	// of it, before it is taken for the remains of a crash. It must be much
	// longer than the moment between storing content and recording it.
	OrphanLife time.Duration

	// RepeatLife is how long a repeated request to publish is recognised.
	RepeatLife time.Duration

	// RecordLife is how long the record of a message is kept, counting from when
	// it was published. It stays for as long as there is content.
	RecordLife time.Duration

	// ClockJump is how far the clock may be from the trusted time before that
	// is taken seriously. Zero means that nothing is too far.
	ClockJump time.Duration

	// ClockWait is for how long to run with a clock that disagrees, before
	// accepting it. Zero means until somebody does.
	ClockWait time.Duration

	// Shortcut is how widely to look for a file that need not be uploaded.
	Shortcut catalogue.Shortcut

	// MaxFile is the largest file accepted, in bytes. Zero means no limit.
	MaxFile int64

	// StagingQuota is how much an account may have in its staging area, in
	// bytes, unless it has a quota of its own. Nil means no limit.
	StagingQuota *int64

	// ReviewMonths is how long until somebody should confirm that a new
	// subscription is still needed. Zero means never.
	ReviewMonths int

	// MinFree is the fraction of the disk to leave free.
	MinFree float64

	// PasswordRounds is how much work it takes to check a password.
	PasswordRounds int

	// Sessions are how long people stay signed in.
	Sessions catalogue.SessionLimits
}

// DefaultSettings are those of the specification.
var DefaultSettings = Settings{
	StagingLife:  7 * 24 * time.Hour,
	OrphanLife:   24 * time.Hour,
	RepeatLife:   7 * 24 * time.Hour,
	RecordLife:   400 * 24 * time.Hour,
	ReviewMonths: 12,
	ClockJump:    24 * time.Hour,
	ClockWait:    72 * time.Hour,
	MinFree:      0.10,

	PasswordRounds: 600_000,
	Sessions:       catalogue.SessionLimits{Idle: 8 * time.Hour, Total: 24 * time.Hour},
}

// Upload receives content for an account's staging area, starting at offset,
// and returns how many bytes are now held. A nil error means that the file is
// complete, matches its fingerprint, and is safely staged.
func (s *Storage) Upload(ctx context.Context, by model.AccountRef, fp model.Fingerprint, name string, offset int64, r io.Reader) (int64, error) {
	request := catalogue.StageRequest{Account: by, Fingerprint: fp, Name: name}
	if err := request.Check(); err != nil {
		return 0, err // better now than after receiving the content
	}
	finished, err := s.begin(ctx, by, fp)
	if err != nil {
		return 0, err
	}
	defer finished()
	held, key, err := s.Content.Write(ctx, by.String(), fp, offset, r)
	if err != nil {
		return held, err
	}
	// The content has arrived, so record it even if the client has gone.
	ctx = context.WithoutCancel(ctx)
	request.At = s.Now()
	request.Expires = request.At.Add(s.Settings.StagingLife)
	surplus, err := s.Catalogue.Stage(ctx, request, key)
	if err != nil {
		return held, err // Tidy will remove the content
	}
	if surplus != "" {
		// Failing to delete the spare copy is no reason to refuse the upload.
		// Tidy will try again.
		_ = s.Content.Delete(ctx, surplus)
	}
	return held, nil
}

// Tidied says what Tidy removed.
type Tidied struct {
	Unfinished  int                           // partial uploads that were abandoned
	Unpublished map[model.AccountRef]int      // staged files that were never published
	Missed      map[model.SubscriptionRef]int // messages that nobody collected in time
	Shredded    int                           // files that reached their deadline
	Unneeded    int                           // files that nothing refers to any longer
	Orphans     int                           // files that the catalogue did not know of
	Pruned      int                           // records of old messages

	Next time.Time // the next deadline, by TrustedNow, when to call Tidy again; zero if there is none
}

// deleteAll deletes files that the catalogue has forgotten.
func (s *Storage) deleteAll(ctx context.Context, keys []content.Key) error {
	for _, k := range keys {
		if err := s.Content.Delete(ctx, k); err != nil {
			return err
		}
	}
	return nil
}

// takeOut deletes content that nothing refers to any longer, and returns how many
// files that was.
func (s *Storage) takeOut(ctx context.Context) (n int, err error) {
	for {
		keys, err := s.Catalogue.TakeGarbage(ctx, batch)
		if err != nil {
			return n, err
		}
		// Whoever asked for this may leave, but these are gone from the catalogue.
		if err := s.deleteAll(context.WithoutCancel(ctx), keys); err != nil {
			return n, err
		}
		if n += len(keys); len(keys) < batch {
			return n, nil
		}
	}
}

// makeRoom reclaims space if storing so many more bytes would leave too little
// free. It returns false if that is not possible, in which case nothing is lost.
func (s *Storage) makeRoom(ctx context.Context, bytes int64) (bool, error) {
	// One at a time, or several uploads could each reclaim the same shortfall.
	s.reclaiming.Lock()
	defer s.reclaiming.Unlock()
	short, err := s.short(ctx, bytes)
	if err != nil {
		return false, err
	} else if short <= 0 {
		return true, nil
	}
	// Do not touch anything of value while there is rubbish.
	if _, err := s.takeOut(ctx); err != nil {
		return false, err
	}
	if short, err = s.short(ctx, bytes); err != nil {
		return false, err
	} else if short <= 0 {
		return true, nil
	}
	removed, ok, err := s.Catalogue.Reclaim(ctx, s.TrustedNow(), short)
	if err != nil || !ok {
		return false, err
	}
	if s.Reclaimed != nil {
		s.Reclaimed(removed)
	}
	return true, s.deleteAll(context.WithoutCancel(ctx), removed.Files)
}

// short returns how much more space is needed to store so many bytes.
func (s *Storage) short(ctx context.Context, bytes int64) (int64, error) {
	free, total, err := s.Content.Space(ctx)
	return s.Floor(total) - (free - bytes), err
}

// Floor is how much space to leave free, in bytes.
func (s *Storage) Floor(total int64) int64 {
	return int64(math.Ceil(s.Settings.MinFree * float64(total)))
}

const batch = 500

// Tidy removes whatever has reached its deadline, has expired, or is no longer
// needed. It does not reclaim space; Accept does, when somebody needs it. It is
// safe to run at any time, and to interrupt.
func (s *Storage) Tidy(ctx context.Context) (t Tidied, err error) {
	now := s.TrustedNow()
	// Deadlines come first, so that no other failure can get in their way.
	shredded, next, err := s.Catalogue.Shred(ctx, now)
	if err != nil {
		return t, err
	}
	t.Next, t.Shredded, t.Missed = next, len(shredded.Files), shredded.Missed
	if err := s.deleteAll(ctx, shredded.Files); err != nil {
		return t, err
	}
	if t.Unfinished, err = s.Content.DiscardStale(ctx, now.Add(-s.Settings.StagingLife)); err != nil {
		return t, err
	}
	if t.Unpublished, err = s.Catalogue.ExpireStaging(ctx, now); err != nil {
		return t, err
	}
	if t.Unneeded, err = s.takeOut(ctx); err != nil {
		return t, err
	}
	for {
		n, err := s.Catalogue.Prune(ctx, now.Add(-s.Settings.RecordLife), batch)
		if err != nil {
			return t, err
		}
		if t.Pruned += n; n < batch {
			break
		}
	}
	for {
		if n, err := s.Catalogue.PruneEvents(ctx, now.Add(-s.Settings.RecordLife), batch); err != nil {
			return t, err
		} else if n < batch {
			break
		}
	}
	if err := s.Catalogue.PruneSessions(ctx, s.Now(), s.Settings.Sessions); err != nil {
		return t, err
	}
	var keys []content.Key
	flush := func() error {
		orphans, err := s.Catalogue.Forgotten(ctx, keys)
		if err != nil {
			return err
		}
		for _, k := range orphans {
			if err := s.Content.Delete(ctx, k); err != nil {
				return err
			}
			t.Orphans++
		}
		keys = keys[:0]
		return nil
	}
	err = s.Content.Keys(ctx, now.Add(-s.Settings.OrphanLife), func(k content.Key) error {
		if keys = append(keys, k); len(keys) < batch {
			return nil
		}
		return flush()
	})
	if err != nil {
		return t, err
	}
	return t, flush()
}
