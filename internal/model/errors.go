package model

import (
	"errors"
	"fmt"
)

// These are the ways an operation can be refused. Implementations wrap them
// with detail, so compare with errors.Is.
var (
	ErrInvalid  = errors.New("invalid")
	ErrNotFound = errors.New("not found")
	ErrExists   = errors.New("already exists")

	// ErrMismatch means content does not match its fingerprint.
	ErrMismatch = errors.New("content does not match its fingerprint")

	// ErrTooLarge means that a file is larger than the server or the channel
	// accepts.
	ErrTooLarge = errors.New("file is too large")

	// ErrName means that a channel's naming policy refuses a name.
	ErrName = errors.New("the name is not acceptable")

	// ErrNotPublisher and ErrNotSubscriber mean the account lacks the role.
	ErrNotPublisher  = errors.New("not a publisher on the channel")
	ErrNotSubscriber = errors.New("not a subscriber on the subscription")

	// ErrAmbiguousPublisher means the account has several publisher records on
	// a channel and did not say which to use.
	ErrAmbiguousPublisher = errors.New("account has several publisher records on the channel; name one")

	// ErrPublishedDifferently means a staged file has already been published,
	// by a request that differs from this one.
	ErrPublishedDifferently = errors.New("already published differently; stage it again")

	// ErrNotQueue means the subscription is not a queue.
	ErrNotQueue = errors.New("the subscription is not a queue")

	// ErrCourtesy means that a subscription keeps no track of files.
	ErrCourtesy = errors.New("this is a courtesy subscription, which keeps no track of files, so there is nothing to acknowledge")

	// ErrClaimFirst means a message in a queue was treated as if it were not.
	ErrClaimFirst = errors.New("this is work in a queue, which must be claimed first")

	// ErrUnknownCertificate means a certificate belongs to no account that can
	// sign in.
	ErrUnknownCertificate = errors.New("the certificate is not registered to any account that can sign in")

	// ErrAmbiguousCertificate means a certificate could belong to more than one
	// account.
	ErrAmbiguousCertificate = errors.New("the certificate is registered to more than one account, by its different names")

	// ErrStale means a record has changed since the caller read it.
	ErrStale = errors.New("it has changed since you read it")

	// ErrForbidden means the account lacks the role that something needs.
	ErrForbidden = errors.New("not permitted")

	// ErrLastAdministrator means a change would leave nobody in charge.
	ErrLastAdministrator = errors.New("this is the last administrator who can sign in")

	// ErrUnproven means that saying who one is was not enough.
	ErrUnproven = errors.New("prove who you are, with a secret or a certificate")

	// ErrBadSecret means the account does not exist, or the secret is not one of
	// its own. It does not say which.
	ErrBadSecret = errors.New("unknown account or wrong secret")

	// ErrNoSession means that a session has ended, or never was.
	ErrNoSession = errors.New("you are not signed in, or no longer")

	// ErrExpiredPassword means that a temporary password is too old to use.
	ErrExpiredPassword = errors.New("this temporary password has expired; ask an administrator for another")

	// ErrNotPerson means that an account cannot have a password.
	ErrNotPerson = errors.New("only an account whose kind is person can have a password")

	// ErrClosed means a channel or a subscription has come to an end, so files can
	// no longer pass through it.
	ErrClosed = errors.New("no longer in use")

	// ErrEnded means that something cannot be changed because it has ended.
	ErrEnded = errors.New("it has already ended")

	// ErrDamaged means that content was damaged while it was stored, or never
	// arrived with the rest of a channel.
	ErrDamaged = errors.New("the stored file is damaged or missing; uploading it again will repair it")

	// ErrNotKept means that content was deleted, because nobody needed it any
	// longer.
	ErrNotKept = errors.New("the content is no longer kept")

	// ErrSettled means a delivery was missed or cancelled, so it can no longer
	// be acknowledged.
	ErrSettled = errors.New("delivery is no longer pending")
)

// FieldError says which part of a record is at fault.
type FieldError struct {
	Field string
	Err   error
}

func (e *FieldError) Error() string { return e.Err.Error() }
func (e *FieldError) Unwrap() error { return e.Err }

// InvalidField is a FieldError that wraps ErrInvalid.
func InvalidField(field, format string, args ...any) error {
	return &FieldError{field, fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))}
}

// AtField notes which field an error, if there is one, is about.
func AtField(field string, err error) error {
	if err == nil {
		return nil
	}
	return &FieldError{field, err}
}
