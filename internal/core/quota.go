package core

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// ErrOverQuota means an account has too much in its staging area already.
var ErrOverQuota = errors.New("staging area is full")

// uploads keeps track of the uploads in progress.
type uploads struct {
	mu    sync.Mutex
	files map[model.AccountRef]map[model.Fingerprint]int
}

// Quota returns an account's staging quota in bytes, or nil if it has none.
func (s *Storage) Quota(a catalogue.Account) *int64 {
	if a.StagingQuota != nil {
		return a.StagingQuota
	}
	return s.Settings.StagingQuota
}

// checkQuota decides whether an account has room for another file. Every file
// counts in full from the moment its upload starts, even if somebody else has
// it too. Published files do not count, nor does anything already accepted.
func (s *Storage) checkQuota(ctx context.Context, by model.AccountRef, fp model.Fingerprint) error {
	s.arriving.mu.Lock()
	defer s.arriving.mu.Unlock()
	return s.checkQuotaLocked(ctx, by, fp)
}

func (s *Storage) checkQuotaLocked(ctx context.Context, by model.AccountRef, fp model.Fingerprint) error {
	a, err := s.Catalogue.GetAccount(ctx, by)
	if err != nil {
		return err
	}
	quota := s.Quota(a)
	if quota == nil {
		return nil
	}
	files, err := s.staging(ctx, by)
	if err != nil {
		return err
	}
	counted := map[model.Fingerprint]bool{}
	for f := range s.arriving.files[by] {
		counted[f] = true
	}
	for _, f := range files {
		if f.State != Published {
			counted[f.Fingerprint] = true
		}
	}
	if counted[fp] {
		return nil
	}
	left := *quota
	for f := range counted {
		left -= f.Length
	}
	if fp.Length > left {
		return fmt.Errorf("%w: %d of %d bytes are left; publish or discard something first", ErrOverQuota, max(left, 0), *quota)
	}
	return nil
}

// begin checks the quota again and counts an upload against it, as one step,
// so that several uploads started at once cannot all fit in the same space.
// The caller must call finished.
func (s *Storage) begin(ctx context.Context, by model.AccountRef, fp model.Fingerprint) (finished func(), err error) {
	u := &s.arriving
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := s.checkQuotaLocked(ctx, by, fp); err != nil {
		return nil, err
	}
	if u.files == nil {
		u.files = map[model.AccountRef]map[model.Fingerprint]int{}
	}
	if u.files[by] == nil {
		u.files[by] = map[model.Fingerprint]int{}
	}
	u.files[by][fp]++
	return func() {
		u.mu.Lock()
		defer u.mu.Unlock()
		if u.files[by][fp]--; u.files[by][fp] == 0 {
			delete(u.files[by], fp)
		}
		if len(u.files[by]) == 0 {
			delete(u.files, by)
		}
	}, nil
}
