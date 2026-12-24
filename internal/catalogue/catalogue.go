// Package catalogue defines where Panama's records are kept: who may publish
// and collect, what has been published, and what is still owed to whom.
package catalogue

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Created says when a record was made, and by whom.
type Created struct {
	At time.Time
	By string // an account, or "panama" for the server itself
}

// About is the part of a record that is there for people: what it is for, and
// whom to ask about it. See section 3 of the specification.
type About struct {
	Title   string
	Purpose string // required
	Team    string // required
	Contact string
}

func (a About) check() error {
	if strings.TrimSpace(a.Purpose) == "" {
		return fmt.Errorf("%w: purpose is required", model.ErrInvalid)
	}
	if strings.TrimSpace(a.Team) == "" {
		return fmt.Errorf("%w: team is required", model.ErrInvalid)
	}
	return nil
}

// Group is a tenant or organisational unit.
type Group struct {
	Name    string
	Title   string
	Created Created
}

// Account is a person or a system.
type Account struct {
	model.AccountRef
	Title   string
	Created Created
}

// Channel is a named stream of files.
type Channel struct {
	model.ChannelRef
	About
	Created Created
}

// Publisher is a standing arrangement to send files to a channel.
type Publisher struct {
	model.PublisherRef
	About
	Accounts []model.AccountRef // at least one
	Created  Created
}

// Subscription is a standing arrangement to collect files from a channel.
type Subscription struct {
	model.SubscriptionRef
	About
	Accounts []model.AccountRef // at least one
	Created  Created
}

// Check reports whether the record is acceptable. Implementations call it
// before storing anything.
func (g Group) Check() error   { return model.CheckName(g.Name) }
func (a Account) Check() error { return a.AccountRef.Check() }
func (c Channel) Check() error { return firstError(c.ChannelRef.Check(), c.About.check()) }
func (p Publisher) Check() error {
	return firstError(p.PublisherRef.Check(), p.About.check(), checkAccounts(p.Accounts))
}
func (s Subscription) Check() error {
	return firstError(s.SubscriptionRef.Check(), s.About.check(), checkAccounts(s.Accounts))
}

func checkAccounts(refs []model.AccountRef) error {
	if len(refs) == 0 {
		return fmt.Errorf("%w: at least one account is required", model.ErrInvalid)
	}
	seen := map[model.AccountRef]bool{}
	for _, r := range refs {
		if err := r.Check(); err != nil {
			return err
		}
		if seen[r] {
			return fmt.Errorf("%w: account %s is listed twice", model.ErrInvalid, r)
		}
		seen[r] = true
	}
	return nil
}

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// Secret is what an account uses to prove who it is. Only a hash is kept.
type Secret struct {
	Account model.AccountRef
	ID      string
	Title   string
	Hash    [32]byte
	Created Created
}

// Shortcut says how widely to look for a file that need not be uploaded
// because it is already held. See section 4.5 of the specification.
type Shortcut int

const (
	ShortcutGroup  Shortcut = iota // in the account's own group, or uploaded by it
	ShortcutServer                 // anywhere
	ShortcutOff                    // nowhere
)

// StageRequest records a file in an account's staging area.
type StageRequest struct {
	Account     model.AccountRef
	Fingerprint model.Fingerprint
	Name        string // optional
	At          time.Time
	Expires     time.Time
}

func (r StageRequest) Check() error { return checkOptionalName(r.Name) }

func checkOptionalName(s string) error {
	if s == "" {
		return nil
	}
	return model.CheckName(s)
}

// StagedFile is a complete file in a staging area.
type StagedFile struct {
	Fingerprint model.Fingerprint
	Name        string
	Updated     time.Time // when it was last staged or published
	Expires     time.Time
	Published   bool
}

// Target is a channel to publish to.
type Target struct {
	Channel   model.ChannelRef
	Publisher string // needed only if the account has several on the channel
}

// MaxDescription is the longest description a message may have, in bytes.
const MaxDescription = 4000

// PublishRequest publishes a staged file.
type PublishRequest struct {
	Account     model.AccountRef
	Fingerprint model.Fingerprint
	Targets     []Target // at least one, on different channels
	Name        string   // if empty, the name it was staged under, or else its fingerprint
	Description string
	At          time.Time

	// RememberUntil is how long a repeat of this request will be recognised.
	RememberUntil time.Time
}

func (r PublishRequest) Check() error {
	if len(r.Targets) == 0 {
		return fmt.Errorf("%w: at least one channel is required", model.ErrInvalid)
	}
	seen := map[model.ChannelRef]bool{}
	for _, t := range r.Targets {
		if err := firstError(t.Channel.Check(), checkOptionalName(t.Publisher)); err != nil {
			return err
		}
		if seen[t.Channel] {
			return fmt.Errorf("%w: channel %s is named twice", model.ErrInvalid, t.Channel)
		}
		seen[t.Channel] = true
	}
	if len(r.Description) > MaxDescription {
		return fmt.Errorf("%w: description is too long", model.ErrInvalid)
	}
	return checkOptionalName(r.Name)
}

// Published is the result of publishing to one channel.
type Published struct {
	Channel model.ChannelRef
	Message string // ID
	Name    string
}

// Publication is everything that one request published.
type Publication struct {
	Messages []Published
	Repeated bool // it was done earlier, by an identical request
}

// Pending is a message waiting to be collected.
type Pending struct {
	Message     string // ID
	Fingerprint model.Fingerprint
	Name        string
	Description string
	Publisher   string
	Published   time.Time
	Fetched     time.Time // when it was last fetched; zero if it never was
	Content     content.Key
}

// Catalogue keeps the records. Implementations must pass cataloguetest.Run.
//
// Every method either does all that it describes or, if it returns an error,
// nothing. Once a method that changes something has returned nil, the change
// must survive a power failure. Any number of calls may be made at once.
//
// Times are kept to the millisecond.
type Catalogue interface {
	// The Create methods fail with model.ErrInvalid if the record is not
	// acceptable, model.ErrExists if the name is taken, and model.ErrNotFound
	// if it refers to something that does not exist.
	CreateGroup(context.Context, Group) error
	CreateAccount(context.Context, Account) error
	CreateChannel(context.Context, Channel) error
	CreatePublisher(context.Context, Publisher) error
	CreateSubscription(context.Context, Subscription) error
	CreateSecret(context.Context, Secret) error

	// Authenticate checks that a secret belongs to an account. If not, it
	// fails with model.ErrBadSecret.
	Authenticate(ctx context.Context, a model.AccountRef, hash [32]byte) error

	// IsPublisher reports whether an account is a publisher on any channel.
	IsPublisher(context.Context, model.AccountRef) (bool, error)

	// Stage records that an account has uploaded a file, stored under key.
	//
	// If the same content is already held, the existing copy is used, and
	// surplus is the key of the new one, for the caller to delete. Otherwise
	// surplus is empty.
	//
	// If the account already has the file staged, its name and expiry are
	// updated. If it has already published it, the file can be published
	// again.
	Stage(ctx context.Context, r StageRequest, key content.Key) (surplus content.Key, err error)

	// StageHeld does the same without an upload, if the file is already held
	// and the shortcut allows it. If not, it returns false and changes
	// nothing.
	//
	// Whatever the shortcut, a file that the account has staged and not yet
	// published counts as held, so that repeating an upload is harmless.
	StageHeld(ctx context.Context, r StageRequest, s Shortcut) (bool, error)

	// IsHeld returns what StageHeld would, and changes nothing.
	IsHeld(ctx context.Context, a model.AccountRef, fp model.Fingerprint, s Shortcut) (bool, error)

	// Staged lists an account's staging area, oldest first.
	Staged(context.Context, model.AccountRef) ([]StagedFile, error)

	// Unstage removes a file from a staging area. It fails with
	// model.ErrNotFound if the file is not there, or has been published.
	Unstage(context.Context, model.AccountRef, model.Fingerprint) error

	// Publish creates a message in every channel named, and a delivery for
	// every subscription to each. Results are in the order of the targets.
	//
	// Repeating a request returns the original results. A request that differs
	// from the one already carried out fails with
	// model.ErrPublishedDifferently.
	//
	// It fails with model.ErrNotFound if the file is not staged or a channel
	// does not exist, model.ErrNotPublisher if the account may not publish to
	// a channel, and model.ErrAmbiguousPublisher if a target must name one.
	Publish(context.Context, PublishRequest) (Publication, error)

	// Pending lists what a subscription has yet to acknowledge, oldest first.
	// It fails with model.ErrNotSubscriber if the account may not collect.
	Pending(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, limit int) ([]Pending, error)

	// Fetch returns a message so that its content can be collected, and records
	// the time. Messages already acknowledged can be fetched again while their
	// content lasts. It fails as Acknowledge does, except that there is no
	// fingerprint to be wrong.
	Fetch(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, at time.Time) (Pending, error)

	// Acknowledge records that a message was received. Repeating it is
	// harmless. It fails with model.ErrMismatch if the fingerprint is not that
	// of the message, model.ErrSettled if the delivery was missed or
	// cancelled, and otherwise as Pending does.
	Acknowledge(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, fp model.Fingerprint, at time.Time) error

	// ExpireStaging empties staging areas of everything that expired at or
	// before the given time. It returns how many files had never been
	// published.
	ExpireStaging(ctx context.Context, now time.Time) (int, error)

	// TakeGarbage forgets up to limit files that nothing needs any longer, and
	// returns their keys, for the caller to delete. If the caller fails to,
	// Forgotten will find them.
	TakeGarbage(ctx context.Context, limit int) ([]content.Key, error)

	// Forgotten returns those of the given keys that are not in the catalogue.
	Forgotten(context.Context, []content.Key) ([]content.Key, error)

	Close() error
}
