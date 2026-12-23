// Package core holds Panama's rules. It depends on the interfaces of the
// content store and the catalogue, and never on a particular implementation.
package core

import (
	"context"
	"io"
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
	Now       func() time.Time // time.Now, unless testing
}

// Settings are the limits that Storage applies.
type Settings struct {
	// StagingLife is how long unpublished and unfinished uploads are kept.
	StagingLife time.Duration

	// OrphanLife is how long content may exist without the catalogue knowing
	// of it, before it is taken for the remains of a crash. It must be much
	// longer than the moment between storing content and recording it.
	OrphanLife time.Duration
}

// DefaultSettings are those of the specification.
var DefaultSettings = Settings{StagingLife: 7 * 24 * time.Hour, OrphanLife: 24 * time.Hour}

// Upload receives content for an account's staging area, starting at offset,
// and returns how many bytes are now held. A nil error means that the file is
// complete, matches its fingerprint, and is safely staged.
func (s *Storage) Upload(ctx context.Context, by model.AccountRef, fp model.Fingerprint, name string, offset int64, r io.Reader) (int64, error) {
	request := catalogue.StageRequest{Account: by, Fingerprint: fp, Name: name, Expires: s.Now().Add(s.Settings.StagingLife)}
	if err := request.Check(); err != nil {
		return 0, err // better now than after receiving the content
	}
	held, key, err := s.Content.Write(ctx, by.String(), fp, offset, r)
	if err != nil {
		return held, err
	}
	// The content has arrived, so record it even if the client has gone.
	ctx = context.WithoutCancel(ctx)
	request.Expires = s.Now().Add(s.Settings.StagingLife)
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

// Tidied says what Tidy did.
type Tidied struct {
	Unfinished  int // uploads abandoned partway
	Unpublished int // staged files that were never published
	Unneeded    int // files deleted because nothing needs them
	Orphans     int // files deleted because the catalogue did not know of them
}

const batch = 500

// Tidy removes whatever has expired or is no longer needed. It is safe to run
// at any time, and to interrupt.
func (s *Storage) Tidy(ctx context.Context) (t Tidied, err error) {
	now := s.Now()
	if t.Unfinished, err = s.Content.DiscardStale(ctx, now.Add(-s.Settings.StagingLife)); err != nil {
		return t, err
	}
	if t.Unpublished, err = s.Catalogue.ExpireStaging(ctx, now); err != nil {
		return t, err
	}
	for {
		keys, err := s.Catalogue.TakeGarbage(ctx, batch)
		if err != nil {
			return t, err
		}
		for _, k := range keys {
			if err := s.Content.Delete(ctx, k); err != nil {
				return t, err
			}
			t.Unneeded++
		}
		if len(keys) < batch {
			break
		}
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
