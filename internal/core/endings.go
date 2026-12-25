package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Withdraw takes back a message, and deletes its content at once if nothing else
// needs it.
func (s *Storage) Withdraw(ctx context.Context, by model.AccountRef, ch model.ChannelRef, message string, why catalogue.Note) error {
	if err := s.Catalogue.Withdraw(ctx, by, ch, message, why); err != nil {
		return err
	}
	// It is withdrawn, whatever happens now. Tidy will try again.
	_, _ = s.takeOut(ctx)
	return nil
}

// scanRate limits how fast CheckContent reads, in bytes per second, so that it
// leaves most of the disk's time for real work.
const scanRate = 50_000_000

// CheckContent reads the file that has gone unchecked for longest, if that is
// longer than every, to see that it has not been damaged. It returns how long to
// wait before calling it again.
func (s *Storage) CheckContent(ctx context.Context, every time.Duration) (time.Duration, error) {
	const rest = time.Hour // something may arrive, or be due, sooner than it seems
	key, last, ok, err := s.Catalogue.LeastChecked(ctx)
	if err != nil || !ok {
		return rest, err
	}
	if wait := last.Add(every).Sub(s.Now()); wait > 0 {
		return min(wait, rest), nil
	}
	f, fault := s.Content.Open(ctx, key)
	if fault == nil {
		fault = verify(ctx, key, f)
		f.Close()
	} else if !errors.Is(fault, model.ErrNotFound) {
		return 0, fault // such as too many open files, which says nothing about this one
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	// It may have been deleted meanwhile, which is no fault, or be known already.
	news, err := s.Catalogue.Checked(ctx, key, s.Now(), fault == nil)
	if err == nil && news && fault != nil {
		err = s.reportDamage(ctx, key, fault)
	}
	return 0, err
}

func (s *Storage) reportDamage(ctx context.Context, key content.Key, fault error) error {
	if s.Damaged != nil {
		s.Damaged(key, fault)
	}
	return s.Catalogue.Record(ctx, catalogue.DamageEvent(key, fault, s.Now()))
}

// verify reads a file, and returns what is wrong with it.
func verify(ctx context.Context, key content.Key, f io.Reader) error {
	want, err := key.Fingerprint()
	if err != nil {
		return err
	}
	sum := sha256.New()
	start, n := time.Now(), int64(0)
	for {
		m, err := io.CopyN(sum, f, 1<<20)
		n += m
		if err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		ahead := time.Duration(float64(n)/scanRate*float64(time.Second)) - time.Since(start)
		select {
		case <-time.After(ahead):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if got := hex.EncodeToString(sum.Sum(nil)); n != want.Length {
		return fmt.Errorf("it has %d bytes, and should have %d", n, want.Length)
	} else if got != want.Hash {
		return fmt.Errorf("its hash is %s", got)
	}
	return nil
}
