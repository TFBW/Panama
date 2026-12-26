package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

func (s *Storage) checkPublisher(ctx context.Context, by model.AccountRef) error {
	ok, err := s.Catalogue.IsPublisher(ctx, by)
	if err == nil && !ok {
		err = fmt.Errorf("%w: only publishers have a staging area", model.ErrNotPublisher)
	}
	return err
}

func (s *Storage) checkSize(fp model.Fingerprint) error {
	if s.Settings.MaxFile > 0 && fp.Length > s.Settings.MaxFile {
		return fmt.Errorf("%w: the limit is %d bytes", model.ErrTooLarge, s.Settings.MaxFile)
	}
	return nil
}

// Held returns how much of a file an account need not send. If that is all of
// it, Accept still has to be called.
func (s *Storage) Held(ctx context.Context, by model.AccountRef, fp model.Fingerprint) (int64, error) {
	if err := s.checkPublisher(ctx, by); err != nil {
		return 0, err
	}
	if held, err := s.Catalogue.IsHeld(ctx, by, fp, s.Settings.Shortcut); err != nil {
		return 0, err
	} else if held {
		return fp.Length, nil
	}
	return s.Content.Held(ctx, by.String(), fp)
}

// Accept decides whether to receive a file, before any content is sent. If the
// file is already held, it is staged at once and Accept returns true. If not,
// a nil error means that Upload may go ahead.
func (s *Storage) Accept(ctx context.Context, by model.AccountRef, fp model.Fingerprint, name string) (staged bool, err error) {
	now := s.Now()
	request := catalogue.StageRequest{Account: by, Fingerprint: fp, Name: name, At: now, Expires: now.Add(s.Settings.StagingLife)}
	if err := errors.Join(request.Check(), s.checkSize(fp)); err != nil {
		return false, err
	}
	if err := s.checkPublisher(ctx, by); err != nil {
		return false, err
	}
	finished, err := s.begin(ctx, by, fp)
	if err != nil {
		return false, err
	}
	defer finished()
	if staged, err := s.Catalogue.StageHeld(ctx, request, s.Settings.Shortcut); staged || err != nil {
		return staged, err
	}
	held, err := s.Content.Held(ctx, by.String(), fp)
	if err != nil {
		return false, err
	}
	// Other uploads may be competing for the same space, so this is no
	// guarantee. If the disk does fill up, Upload fails cleanly.
	if room, err := s.makeRoom(ctx, fp.Length-held); err != nil {
		return false, err
	} else if !room {
		return false, content.ErrNoSpace
	}
	return false, nil
}

// State says how far a file in a staging area has got.
type State string

const (
	Partial   State = "partial"   // some content is missing
	Staged    State = "staged"    // ready to publish
	Published State = "published" // kept only to recognise a repeated request
)

// StagedFile is a file in a staging area, whether or not it is complete.
type StagedFile struct {
	Fingerprint model.Fingerprint
	Name        string
	Held        int64
	State       State
	Updated     time.Time
	Expires     time.Time
}

// Staging lists an account's staging area, oldest first.
func (s *Storage) Staging(ctx context.Context, by model.AccountRef) ([]StagedFile, error) {
	if err := s.checkPublisher(ctx, by); err != nil {
		return nil, err
	}
	return s.staging(ctx, by)
}

func (s *Storage) staging(ctx context.Context, by model.AccountRef) ([]StagedFile, error) {
	// Look for unfinished uploads first. If one finishes between the two
	// queries, it is then listed twice, and not missed.
	unfinished, err := s.Content.Unfinished(ctx, by.String())
	if err != nil {
		return nil, err
	}
	complete, err := s.Catalogue.Staged(ctx, by)
	if err != nil {
		return nil, err
	}
	var out []StagedFile
	for _, u := range unfinished {
		out = append(out, StagedFile{Fingerprint: u.Fingerprint, Held: u.Held, State: Partial, Updated: u.Touched, Expires: u.Touched.Add(s.Settings.StagingLife)})
	}
	for _, f := range complete {
		state := Staged
		if f.Published {
			state = Published
		}
		out = append(out, StagedFile{Fingerprint: f.Fingerprint, Name: f.Name, Held: f.Fingerprint.Length, State: state, Updated: f.Updated, Expires: f.Expires})
	}
	slices.SortStableFunc(out, func(a, b StagedFile) int { return a.Updated.Compare(b.Updated) })
	return out, nil
}

// Discard removes a file from a staging area, complete or not.
func (s *Storage) Discard(ctx context.Context, by model.AccountRef, fp model.Fingerprint) error {
	unfinished, err := s.Content.Unfinished(ctx, by.String())
	if err != nil {
		return err
	}
	partial := slices.ContainsFunc(unfinished, func(u content.Unfinished) bool { return u.Fingerprint == fp })
	if partial {
		if err := s.Content.Discard(ctx, by.String(), fp); err != nil {
			return err
		}
	}
	err = s.Catalogue.Unstage(ctx, by, fp)
	if partial && errors.Is(err, model.ErrNotFound) {
		return nil
	}
	return err
}

// Publish publishes a staged file to every channel named, or to none.
func (s *Storage) Publish(ctx context.Context, by model.AccountRef, fp model.Fingerprint, to []catalogue.Target, name, description string) (catalogue.Publication, error) {
	now := s.Now()
	p, err := s.Catalogue.Publish(ctx, catalogue.PublishRequest{
		Account: by, Fingerprint: fp, Targets: to, Name: name, Description: description, At: now, RememberUntil: now.Add(s.Settings.RepeatLife),
	})
	if err == nil && !p.Repeated {
		s.arrivals.set()
	}
	return p, err
}

// Preview returns the name that a file would have if it were published now.
func (s *Storage) Preview(ctx context.Context, by model.AccountRef, to catalogue.Target, name string) (string, error) {
	return s.Catalogue.Preview(ctx, by, to, name, s.Now())
}

// await calls look until it finds something or fails, the time is up, or stop
// is closed. It looks again whenever something arrives.
func (s *Storage) await(ctx context.Context, wait time.Duration, stop <-chan struct{}, look func() (found bool, err error)) error {
	timeout := time.NewTimer(wait)
	defer timeout.Stop()
	for {
		// Start listening before looking, so as to miss nothing in between.
		arrived := s.arrivals.next()
		if found, err := look(); found || err != nil || wait <= 0 {
			return err
		}
		select {
		case <-arrived:
		case <-timeout.C:
			return nil
		case <-stop:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// Pending lists what a subscription is owed. If there is nothing, it waits
// until something arrives, the time is up, or stop is closed. If after is not
// empty, it leaves out everything up to that message.
func (s *Storage) Pending(ctx context.Context, by model.AccountRef, sub model.SubscriptionRef, after string, limit int, wait time.Duration, stop <-chan struct{}) (ps []catalogue.Pending, err error) {
	err = s.await(ctx, wait, stop, func() (bool, error) {
		ps, err = s.Catalogue.Pending(ctx, by, sub, after, limit)
		s.saw(sub, err)
		return len(ps) > 0, err
	})
	return ps, err
}

// Fetch opens the content of a message, and records that it was fetched. The
// caller must close it.
func (s *Storage) Fetch(ctx context.Context, by model.AccountRef, sub model.SubscriptionRef, message string) (catalogue.Pending, io.ReadSeekCloser, error) {
	p, err := s.Catalogue.Fetch(ctx, by, sub, message, s.Now())
	s.saw(sub, err)
	if err != nil {
		return p, nil, err
	}
	f, err := s.open(ctx, p, func() (catalogue.Pending, error) { return s.Catalogue.Fetch(ctx, by, sub, message, s.Now()) })
	return p, f, err
}

// open opens the content of a message. again asks the catalogue for it again.
func (s *Storage) open(ctx context.Context, p catalogue.Pending, again func() (catalogue.Pending, error)) (io.ReadSeekCloser, error) {
	f, err := s.Content.Open(ctx, p.Content)
	if err == nil || !errors.Is(err, model.ErrNotFound) {
		return f, err
	}
	// It may have been given up since the catalogue was asked, in which case the
	// catalogue now says as much; or it was damaged, and somebody repaired it.
	now, err := again()
	if err != nil {
		return nil, err
	}
	if now.Content != p.Content {
		if f, err = s.Content.Open(ctx, now.Content); err == nil || !errors.Is(err, model.ErrNotFound) {
			return f, err
		}
	}
	// Otherwise it is damage, because the catalogue never refers to content that
	// does not exist. It must not look like an ordinary "not found".
	news, err := s.Catalogue.Checked(ctx, now.Content, s.Now(), false)
	if err != nil {
		return nil, err
	} else if !news {
		return nil, model.ErrDamaged // somebody else found it at the same time
	}
	if err := s.reportDamage(ctx, now.Content, errors.New("it is missing")); err != nil {
		return nil, err
	}
	return nil, model.ErrDamaged
}

// Acknowledge records that a message was safely received.
func (s *Storage) Acknowledge(ctx context.Context, by model.AccountRef, sub model.SubscriptionRef, message string, fp model.Fingerprint) error {
	err := s.Catalogue.Acknowledge(ctx, by, sub, message, fp, s.Now())
	s.saw(sub, err)
	return err
}

// signal wakes everyone who is waiting for the next occurrence of something.
type signal struct {
	mu sync.Mutex
	ch chan struct{}
}

// next returns a channel that is closed at the next call to set.
func (s *signal) next() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch == nil {
		s.ch = make(chan struct{})
	}
	return s.ch
}

func (s *signal) set() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ch != nil {
		close(s.ch)
		s.ch = nil
	}
}
