// Package model holds the types and rules shared by every part of Panama. It
// depends on nothing else in the project.
package model

import (
	"fmt"
	"strings"
)

// MaxNameLength is the longest any single part of a name may be.
const MaxNameLength = 200

// CheckName reports whether s is acceptable as one part of a name, or as a
// filename: letters, digits and ". _ ~ -", starting with a letter, digit or
// "_". See section 2.2 of the specification.
func CheckName(s string) error {
	if s == "" {
		return fmt.Errorf("%w: name is empty", ErrInvalid)
	}
	if len(s) > MaxNameLength {
		return fmt.Errorf("%w: name is longer than %d characters", ErrInvalid, MaxNameLength)
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_':
		case i > 0 && (c == '.' || c == '~' || c == '-'):
		default:
			return fmt.Errorf("%w: name %q contains %q at position %d", ErrInvalid, s, c, i+1)
		}
	}
	return nil
}

// AccountRef is the full name of an account.
type AccountRef struct{ Group, Account string }

// ChannelRef is the full name of a channel.
type ChannelRef struct{ Group, Channel string }

// PublisherRef is the full name of a publisher record.
type PublisherRef struct {
	ChannelRef
	Publisher string
}

// SubscriptionRef is the full name of a subscription.
type SubscriptionRef struct {
	ChannelRef
	Subscription string
}

func (r AccountRef) String() string      { return r.Group + "/" + r.Account }
func (r ChannelRef) String() string      { return r.Group + "/" + r.Channel }
func (r PublisherRef) String() string    { return r.ChannelRef.String() + ":" + r.Publisher }
func (r SubscriptionRef) String() string { return r.ChannelRef.String() + "/" + r.Subscription }

// Check reports whether every part of the name is acceptable.
func (r AccountRef) Check() error      { return checkAll(r.Group, r.Account) }
func (r ChannelRef) Check() error      { return checkAll(r.Group, r.Channel) }
func (r PublisherRef) Check() error    { return checkAll(r.Group, r.Channel, r.Publisher) }
func (r SubscriptionRef) Check() error { return checkAll(r.Group, r.Channel, r.Subscription) }

func checkAll(parts ...string) error {
	for _, p := range parts {
		if err := CheckName(p); err != nil {
			return err
		}
	}
	return nil
}

// ParseAccountRef parses "group/account".
func ParseAccountRef(s string) (AccountRef, error) {
	group, account, ok := strings.Cut(s, "/")
	if !ok {
		return AccountRef{}, fmt.Errorf("%w: account %q is not in the form group/account", ErrInvalid, s)
	}
	r := AccountRef{group, account}
	return r, r.Check()
}

// ParseChannelRef parses "group/channel".
func ParseChannelRef(s string) (ChannelRef, error) {
	group, channel, ok := strings.Cut(s, "/")
	if !ok {
		return ChannelRef{}, fmt.Errorf("%w: channel %q is not in the form group/channel", ErrInvalid, s)
	}
	r := ChannelRef{group, channel}
	return r, r.Check()
}
