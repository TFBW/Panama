package model

import "errors"

// These are the ways an operation can be refused. Implementations wrap them
// with detail, so compare with errors.Is.
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")

	// ErrMismatch means content does not match its fingerprint.
	ErrMismatch = errors.New("content does not match its fingerprint")

	// ErrNotPublisher and ErrNotSubscriber mean the account lacks the role.
	ErrNotPublisher  = errors.New("not a publisher on the channel")
	ErrNotSubscriber = errors.New("not a subscriber on the subscription")

	// ErrAmbiguousPublisher means the account has several publisher records on
	// a channel and did not say which to use.
	ErrAmbiguousPublisher = errors.New("account has several publisher records on the channel; name one")

	// ErrPublishedDifferently means a staged file has already been published,
	// by a request that differs from this one.
	ErrPublishedDifferently = errors.New("already published differently; stage it again")

	// ErrBadSecret means the account does not exist, or the secret is not one of
	// its own. It does not say which.
	ErrBadSecret = errors.New("unknown account or wrong secret")

	// ErrSettled means a delivery was missed or cancelled, so it can no longer
	// be acknowledged.
	ErrSettled = errors.New("delivery is no longer pending")
)
