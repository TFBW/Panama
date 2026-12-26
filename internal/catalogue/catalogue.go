// Package catalogue defines where Panama's records are kept: who may publish
// and collect, what has been published, and what is still owed to whom.
package catalogue

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Created says when a record was made, and by whom.
type Created struct {
	At time.Time `json:"at"`
	By string    `json:"by"` // an account, or "panama" for the server itself
}

// About is the part of a record that is there for people: what it is for, and
// whom to ask about it. See section 3 of the specification.
type About struct {
	Title   string `json:"title,omitempty"`
	Purpose string `json:"purpose"` // required
	Team    string `json:"team"`    // required
	Contact string `json:"contact,omitempty"`
}

func (a About) check() error {
	if strings.TrimSpace(a.Purpose) == "" {
		return model.InvalidField("purpose", "purpose is required")
	}
	if strings.TrimSpace(a.Team) == "" {
		return model.InvalidField("team", "team is required")
	}
	return nil
}

// Every record has a version, which goes up by one with each change. The Update
// methods use it to notice that somebody else got there first.

// Group is a tenant or organisational unit.
type Group struct {
	Name    string
	Title   string
	Team    string
	Contact string
	Created Created
	Version int64
}

// Kind says whether an account is a person or a system.
type Kind string

const (
	Person Kind = "person"
	System Kind = "system"
)

// Account is a person or a system.
type Account struct {
	model.AccountRef
	Title         string
	Kind          Kind
	Team          string
	Contact       string
	StagingQuota  *int64 // in bytes; nil to use the server's default
	Disabled      bool
	Administrator bool // changed only by MakeAdministrator

	// BelievedFrom lists the places from which a system need only say who it is, in
	// the form that model.ParseSource takes. It is nil if there are none.
	BelievedFrom []string

	Created  Created
	Version  int64
	LastSeen time.Time // when it last proved who it was; ignored when creating or updating
}

// Channel is a named stream of files.
type Channel struct {
	model.ChannelRef
	About
	Content string // what is in the files, and their format
	Retention
	Naming  Naming
	Open    bool   // whether any account may subscribe itself
	MaxFile *int64 // the largest file to accept, in bytes; nil for no limit
	Stage   Stage  // empty means Active when creating
	Notice  string // shown to users of a deprecated channel
	Created Created
	Version int64

	// These are ignored when creating or updating.
	Readers     int   // subscriptions that have not ended, leaving out courtesies
	Withdrawals int64 // messages that were ever withdrawn
	Published   int64 // messages that ever were
}

// Publisher is a standing arrangement to send files to a channel.
type Publisher struct {
	model.PublisherRef
	About
	Accounts []model.AccountRef // at least one, in order of name

	// ExpectedGapHours is the longest normal time between files. Nil means that
	// nobody expects anything in particular.
	ExpectedGapHours *float64

	Created Created
	Version int64

	// These are ignored when creating or updating.
	LastPublished time.Time // zero if nothing was
	Messages      int64     // that it ever published
	Bytes         int64     // in all of them
	Ended         time.Time // zero if it has not
	ChannelStage  Stage
}

// Subscription is a standing arrangement to collect files from a channel.
type Subscription struct {
	model.SubscriptionRef
	About
	Depends string // what relies on the files
	Queue   bool   // whether subscribers compete for each message

	// Earlier is whether it was owed, from the beginning, what the channel had
	// already. Clients know this as its backlog. It can never be changed.
	Earlier bool

	// Courtesy is whether it only shows what the channel has: everything, or if
	// not Earlier, everything since it was created. It is never owed anything,
	// so it cannot be late or miss anything, no file stays for its sake, and
	// nobody records which files it has had. It can never be changed.
	Courtesy bool

	Accounts []model.AccountRef // at least one, in order of name
	ReviewBy time.Time          // midnight UTC, when to ask if it is still needed; zero for never
	Created  Created
	Version  int64

	// These are ignored when creating or updating.
	Backlog       Backlog // all that it is owed, whenever that was published
	Activity      Activity
	SilencedUntil time.Time // when to alert people again; zero if never silenced
	Retention     Retention // the channel's
	Ended         time.Time // zero if it has not
}

// Activity is when things last happened to a subscription, or zero.
type Activity struct {
	Seen         time.Time // any request from a subscriber; use LastSeen, which is surer
	Fetched      time.Time
	Acknowledged time.Time
	Missed       time.Time // something was deleted before it was collected

	Acknowledgements int64 // how many there ever were
	Misses           int64
}

// Backlog is what a subscription is owed.
type Backlog struct {
	Messages int64 // including those claimed
	Bytes    int64
	Claimed  int64     // messages claimed from a queue and not finished
	Oldest   time.Time // when the oldest was published; zero if there are none

	// Since is when the minimum retention started of whichever comes to the end
	// of that first, leaving out those claimed. That is when it was published
	// or, if later, queued again.
	Since time.Time

	OldestClaim time.Time // when the oldest current claim was made
}

// Check reports whether the record is acceptable. Implementations call it
// before storing anything.
func (g Group) Check() error { return model.AtField("name", model.CheckName(g.Name)) }

func (a Account) Check() error {
	if err := a.AccountRef.Check(); err != nil {
		return model.AtField("name", err)
	}
	if a.Kind != Person && a.Kind != System {
		return model.InvalidField("kind", "kind must be %q or %q", Person, System)
	}
	if a.StagingQuota != nil && *a.StagingQuota < 0 {
		return model.InvalidField("staging_quota_bytes", "a quota cannot be negative")
	}
	if len(a.BelievedFrom) > 0 && a.Kind != System {
		return model.InvalidField("believed_from", "only a system can be believed without proof; a person has to sign in, or use a secret")
	}
	if len(a.BelievedFrom) > maxSources {
		return model.InvalidField("believed_from", "there can be at most %d places; use ranges", maxSources)
	}
	for _, text := range a.BelievedFrom {
		if _, err := model.ParseSource(text); err != nil {
			return model.InvalidField("believed_from", "%v", err)
		}
	}
	return nil
}

const maxSources = 1000

// Believed reports whether what comes from a place, and says that it is this
// account, can be believed without proof.
func (a Account) Believed(from model.Place) bool {
	return slices.ContainsFunc(a.BelievedFrom, func(text string) bool {
		s, err := model.ParseSource(text)
		return err == nil && s.Has(from)
	})
}

func checkLimit(bytes *int64) error {
	if bytes != nil && *bytes < 1 {
		return model.InvalidField("max_file_bytes", "max_file_bytes must be more than 0, or null for no limit")
	}
	return nil
}

func (c Channel) Check() error {
	return firstError(model.AtField("name", c.ChannelRef.Check()), c.About.check(), c.Retention.check(), c.Naming.check(), checkLimit(c.MaxFile), c.Stage.check(), checkNotice(c.Notice))
}

func (p Publisher) Check() error {
	return firstError(model.AtField("name", p.PublisherRef.Check()), p.About.check(), checkAccounts(p.Accounts), checkGap(p.ExpectedGapHours))
}

func (s Subscription) Check() error {
	return firstError(model.AtField("name", s.SubscriptionRef.Check()), s.About.check(), checkAccounts(s.Accounts), s.checkCourtesy())
}

func (s Subscription) checkCourtesy() error {
	switch {
	case s.Courtesy && s.Queue:
		return model.InvalidField("queue", "a courtesy subscription cannot be a queue")
	case s.Courtesy && s.Depends != "":
		return model.InvalidField("depends", "nothing can depend on a courtesy subscription, because files do not wait for it; make it an ordinary one")
	}
	return nil
}

func checkAccounts(refs []model.AccountRef) error {
	if len(refs) == 0 {
		return model.InvalidField("accounts", "at least one account is required")
	}
	seen := map[model.AccountRef]bool{}
	for _, r := range refs {
		if err := r.Check(); err != nil {
			return model.AtField("accounts", err)
		}
		if seen[r] {
			return model.InvalidField("accounts", "account %s is listed twice", r)
		}
		seen[r] = true
	}
	return nil
}

// Page asks for part of a list, in order of name.
type Page struct {
	After string // start after this name
	Limit int
}

// Role is something that an account may do.
type Role struct{ Role, On string }

func firstError(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

// Credential is one of the ways that an account can prove who it is: a secret,
// or a certificate if Certificate is not nil.
type Credential struct {
	Account     model.AccountRef
	ID          string
	Title       string
	Hash        [32]byte // of the secret, which is itself not kept
	Certificate *Certificate
	Created     Created
	LastUsed    time.Time // zero if never
}

// Certificate says which certificates belong to an account. That is either one
// in particular, or those that a CA issues to a subject or a DNS name. Any one
// of these can belong to only one account.
type Certificate struct {
	Pinned  []byte   // the certificate itself, in DER form
	KeyHash [32]byte // of the key in it, which is what identifies it

	CA      string // the name of the CA in the server's configuration
	Subject string // in the form that certs.ParseSubject returns
	DNSName string // in lower case

	// Expires is when the certificate most recently presented runs out. It is
	// zero if there has been none. It can be out of date by CertificateNews.
	Expires time.Time
}

// CertificateNews is how often to update the expiry date of a certificate. Many
// machines may share a subject, and take turns to present different ones.
const CertificateNews = time.Hour

// Check reports whether the record is acceptable.
func (c Credential) Check() error {
	t := c.Certificate
	switch {
	case t == nil:
		return nil
	case t.Pinned != nil:
		if t.CA+t.Subject+t.DNSName != "" {
			return model.InvalidField("certificate", "give either a certificate, or a CA with a subject or DNS name")
		}
	case t.CA == "":
		return model.InvalidField("ca", "give either a certificate, or a CA with a subject or DNS name")
	case (t.Subject == "") == (t.DNSName == ""):
		return model.InvalidField("subject", "with a CA, give either a subject or a DNS name")
	}
	return nil
}

// Presented is what a client's certificate says about it, once it has been
// checked.
type Presented struct {
	KeyHash  [32]byte
	CAs      []string // that issued it, among those in the configuration
	Subject  string
	DNSNames []string // in lower case
	Expires  time.Time
	At       time.Time // when it was presented
	Problem  string    // why it is from none of the CAs, if there is more to say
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
	Name        string   // if empty, the name it was staged under, or else its fingerprint; each channel's policy can change it
	Description string
	At          time.Time

	// RememberUntil is how long a repeat of this request will be recognised.
	RememberUntil time.Time
}

func (t Target) Check() error { return firstError(t.Channel.Check(), checkOptionalName(t.Publisher)) }

func (r PublishRequest) Check() error {
	if len(r.Targets) == 0 {
		return fmt.Errorf("%w: at least one channel is required", model.ErrInvalid)
	}
	seen := map[model.ChannelRef]bool{}
	for _, t := range r.Targets {
		if err := t.Check(); err != nil {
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

// Work is a message that an account has claimed from a queue.
type Work struct {
	Item         string // ID, different for each claim
	Subscription model.SubscriptionRef
	Account      model.AccountRef
	Worker       string // a label for whatever has it; may be empty
	Claimed      time.Time
	Claims       int // how often the message has been claimed, this time included
	Pending
}

// Claim is a request for the oldest message in a queue.
type Claim struct {
	Account      model.AccountRef
	Subscription model.SubscriptionRef
	Worker       string // optional
	At           time.Time
}

// Check reports whether the request makes sense.
func (c Claim) Check() error { return checkOptionalName(c.Worker) }

// Sightings is when each of these was last seen.
type Sightings struct {
	Subscriptions map[model.SubscriptionRef]time.Time
	Accounts      map[model.AccountRef]time.Time
	Credentials   map[string]time.Time // by ID
}

// Statistics is an overview, for metrics.
type Statistics struct {
	Channels      []Channel
	Publishers    []Publisher
	Subscriptions []Subscription
	Staging       []StagingStatistics // only of accounts with something there
	Certificates  []CertificateExpiry // the latest for each account that has one
	HeldBytes     int64               // of content, for the whole server; each file counts once
	Damaged       int64               // files, for the whole server

	// These are the parts of HeldBytes that can be reclaimed: without loss, and
	// only by losing files that somebody is still owed.
	Reclaimable, ReclaimableAtLoss int64
}

// Removed is what was lost to make room, or because its time was up.
type Removed struct {
	Missed map[model.SubscriptionRef]int // messages that nobody had collected; those with none are left out
	Files  []content.Key                 // for the caller to delete
	Bytes  int64                         // in Files
}

// StagingStatistics is what an account has staged and not published.
type StagingStatistics struct {
	Account model.AccountRef
	Files   int64
	Bytes   int64
	Oldest  time.Time
}

// CertificateExpiry is when an account's certificate runs out.
type CertificateExpiry struct {
	Account model.AccountRef
	Expires time.Time
}

// Clock is what is known about the time. See core.Storage.WatchClock.
type Clock struct {
	Trusted  time.Time     // what the time was when this was recorded, as far as can be told
	Detected time.Time     // when the clock was found to disagree, by that clock; zero if it does not
	Waited   time.Duration // for how long the server has run since then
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
	// if it refers to something that does not exist. A channel that is closed or
	// archived takes no new publishers or subscriptions: model.ErrClosed.
	CreateGroup(context.Context, Group) error
	CreateAccount(context.Context, Account) error
	CreateChannel(context.Context, Channel) error
	CreatePublisher(context.Context, Publisher) error
	CreateSubscription(context.Context, Subscription) error

	// The Get methods fail with model.ErrNotFound.
	GetGroup(ctx context.Context, name string) (Group, error)
	GetAccount(context.Context, model.AccountRef) (Account, error)
	GetChannel(context.Context, model.ChannelRef) (Channel, error)
	GetPublisher(context.Context, model.PublisherRef) (Publisher, error)
	GetSubscription(context.Context, model.SubscriptionRef) (Subscription, error)

	// The List methods fail with model.ErrNotFound if the group or channel does
	// not exist.
	ListGroups(context.Context, Page) ([]Group, error)
	ListAccounts(ctx context.Context, group string, p Page) ([]Account, error)
	ListChannels(ctx context.Context, group string, p Page) ([]Channel, error)
	ListPublishers(context.Context, model.ChannelRef, Page) ([]Publisher, error)
	ListSubscriptions(context.Context, model.ChannelRef, Page) ([]Subscription, error)

	// The Update methods replace everything in a record except its name and how
	// it was created. They fail with model.ErrStale unless its version is still
	// the one given, and otherwise as the Create methods do.
	//
	// Publishers and subscriptions that have ended cannot be changed, which
	// goes for all the methods that would: model.ErrEnded. Archiving a channel
	// cancels every delivery that is waiting or claimed.
	//
	// by says who made the change and when. Changes to channels, publishers and
	// subscriptions are described in a note on the record.
	UpdateGroup(ctx context.Context, g Group, by Created) error

	// UpdateAccount also fails with model.ErrLastAdministrator, rather than
	// disable the last administrator.
	UpdateAccount(ctx context.Context, a Account, by Created) error

	UpdateChannel(ctx context.Context, c Channel, by Created) error
	UpdatePublisher(ctx context.Context, p Publisher, by Created) error
	UpdateSubscription(ctx context.Context, s Subscription, by Created) error

	// EndPublisher and EndSubscription end a relation, and add a note that says
	// why. The record remains, and its name cannot be used again. Whatever a
	// subscription is still owed is cancelled. by must be a subscriber or a
	// manager (see Manages); if not, EndSubscription fails with model.ErrNotSubscriber.
	EndPublisher(ctx context.Context, p model.PublisherRef, why Note) error
	EndSubscription(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, why Note) error

	// Withdraw takes back a message. Nobody can collect it any longer, whoever
	// has not is no longer owed it, and it lets go of its content. A note on
	// the channel says why. by must be an account of the message's publisher or
	// a manager; if not, it fails with model.ErrNotPublisher. It fails
	// with model.ErrEnded if that was done already.
	Withdraw(ctx context.Context, by model.AccountRef, ch model.ChannelRef, message string, why Note) error

	// ListMessages lists a channel's messages, past and present, newest first.
	// If before is not empty, it starts after the message with that ID.
	ListMessages(ctx context.Context, ch model.ChannelRef, before string, limit int) ([]Message, error)

	// RestoreChannel puts a channel from another server under the given name,
	// along with whatever groups and accounts it needs that are not here. Those
	// that are here are left as they are, and so are their credentials.
	//
	// Content does not come with it. Whatever is still owed and is not here
	// counts as damaged, and can be repaired in the same way. Work that was
	// claimed is waiting again.
	//
	// It fails with model.ErrExists if the channel is here, or a message with
	// the same ID is, or a certificate belongs to another account; and with
	// model.ErrInvalid if the dump makes no sense. If dry, it does everything
	// but keep the result.
	RestoreChannel(ctx context.Context, d ChannelDump, as model.ChannelRef, by Created, dry bool) (Restored, error)

	// Supply gives content to a file that is damaged. It fails with
	// model.ErrNotFound if there is no record of the file, and with
	// model.ErrExists if there is nothing wrong with it. On success, old is the
	// key of what it replaces, for the caller to delete.
	Supply(ctx context.Context, key content.Key, at time.Time) (old content.Key, err error)

	// Reconcile is for after the database was restored. present are the files
	// that there are. Any others that the catalogue knows of are damaged, and
	// those present are to be checked before any other. It returns how many of
	// each there are.
	Reconcile(ctx context.Context, present []content.Key, now time.Time) (sound, damaged int, err error)

	// RecheckDamaged makes damaged files the first to be checked again.
	RecheckDamaged(context.Context) error

	// GetMessage returns one message.
	GetMessage(ctx context.Context, ch model.ChannelRef, message string) (Message, error)

	// Involved reports whether an account publishes to a channel, or collects
	// from it.
	Involved(ctx context.Context, a model.AccountRef, ch model.ChannelRef) (bool, error)

	// Prune deletes the records of up to limit messages that were published
	// before the given time and have let go of their content. It returns how
	// many there were. Totals, such as how many were ever published, remain.
	Prune(ctx context.Context, before time.Time, limit int) (int, error)

	// LeastChecked returns the file whose content was checked the longest ago,
	// and when. Arrival counts as a check. It returns false if there are no
	// files.
	LeastChecked(context.Context) (content.Key, time.Time, bool, error)

	// Checked records what a check found. Damaged content cannot be collected
	// or published, and is not held as far as Stage, StageHeld and IsHeld are
	// concerned, so that uploading it again repairs it. A later check can also
	// find that nothing is wrong after all. It returns whether this is news:
	// false if it was known already, or if there is no longer any such file.
	Checked(ctx context.Context, key content.Key, at time.Time, sound bool) (bool, error)

	// ListAccountSubscriptions lists the subscriptions that an account may
	// collect from, in order of their full names, leaving out those that ended.
	ListAccountSubscriptions(context.Context, model.AccountRef, Page) ([]Subscription, error)

	// AddNote adds a note, and returns it with its ID. It fails with
	// model.ErrInvalid or model.ErrNotFound.
	AddNote(context.Context, Subject, Note) (Note, error)

	// ListNotes lists the notes on a record, newest first. If before is not
	// empty, it starts after the note with that ID.
	ListNotes(ctx context.Context, s Subject, before string, limit int) ([]Note, error)

	// Silence holds back alerts about a subscription until the given time, or
	// not at all if that is zero, and adds a note that says why.
	Silence(ctx context.Context, s model.SubscriptionRef, until time.Time, why Note) error

	// Reconfirm changes when a subscription is next to be reviewed, and adds a
	// note. by must be a subscriber or a manager (see Manages). If not, it fails with
	// model.ErrNotSubscriber.
	Reconfirm(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, reviewBy time.Time, n Note) error

	// Collections returns when a subscription's latest messages were
	// acknowledged. The messages are the newest, and come first.
	Collections(ctx context.Context, s model.SubscriptionRef, limit int) ([]time.Time, error)

	// Seen records when accounts last did something. It ignores any that do not
	// exist, and times earlier than those already recorded.
	Seen(context.Context, Sightings) error

	// Statistics returns the records of a group, or of all groups if it is
	// empty. To save time, Accounts are left out of them. So are publishers and
	// subscriptions that have ended, and those of archived channels.
	Statistics(ctx context.Context, group string, now time.Time) (Statistics, error)

	// MakeAdministrator lets an account do anything. RemoveAdministrator stops
	// that; it fails with model.ErrNotFound if the account was not one, and with
	// model.ErrLastAdministrator rather than leave nobody who can sign in.
	MakeAdministrator(ctx context.Context, a model.AccountRef, by Created) error
	RemoveAdministrator(ctx context.Context, a model.AccountRef, by Created) error

	// Administrators lists them, in order of name.
	Administrators(context.Context) ([]model.AccountRef, error)

	// GrantRole gives an account, of any group, a role in a group. It fails with
	// model.ErrExists if the account has that already, and otherwise as the
	// Create methods do.
	GrantRole(context.Context, Grant) error

	// RevokeRole takes it away again. It fails with model.ErrNotFound if the
	// group has no such grant.
	RevokeRole(ctx context.Context, group, id string, by Created) error

	// ListGrants lists the roles granted in a group, oldest first.
	ListGrants(ctx context.Context, group string) ([]Grant, error)

	// Manages reports whether an account may look after the channels of a group:
	// as its channel manager, or an administrator.
	Manages(ctx context.Context, a model.AccountRef, group string) (bool, error)

	// Clock returns what SetClock last recorded, or zero.
	Clock(context.Context) (Clock, error)
	SetClock(context.Context, Clock) error

	// Record adds an event that no other method records.
	Record(context.Context, Event) error

	// Events returns part of the log. It fails with model.ErrNotFound if the
	// group does not exist, and with model.ErrInvalid if After makes no sense.
	// If After is Latest, it returns only the newest event.
	Events(context.Context, EventQuery) ([]Event, error)

	// Announce looks for what has come about because time passed, such as a
	// subscription that is late, and records an event for each that was not
	// announced before. It returns how many.
	Announce(ctx context.Context, now time.Time) (int, error)

	// PruneEvents deletes up to limit events from before the given time, and
	// returns how many there were.
	PruneEvents(ctx context.Context, before time.Time, limit int) (int, error)

	// Roles lists the groups whose channels an account manages, the channels it
	// publishes to, and the subscriptions it collects from.
	Roles(context.Context, model.AccountRef) ([]Role, error)

	// CreateCredential fails as the other Create methods do. ErrExists means
	// that a certificate belongs to an account already, perhaps another.
	CreateCredential(context.Context, Credential) error

	// ListCredentials lists an account's credentials, oldest first.
	ListCredentials(context.Context, model.AccountRef) ([]Credential, error)

	// RevokeCredential deletes a credential. It fails with model.ErrNotFound if the
	// account has none with that ID.
	RevokeCredential(ctx context.Context, a model.AccountRef, id string, by Created) error

	// Authenticate returns the account that a secret belongs to. It fails with
	// model.ErrBadSecret if that is not a, or if the account is disabled. It
	// also returns the ID of the credential.
	Authenticate(ctx context.Context, a model.AccountRef, hash [32]byte) (Account, string, error)

	// SetPassword replaces an account's password, if it has one, and ends all of
	// its sessions but the one with the hash given. It fails with
	// model.ErrNotPerson if the account is not a person's.
	SetPassword(ctx context.Context, a model.AccountRef, p Password, keep [32]byte) error

	// GetPassword fails with model.ErrBadSecret if there is no such account, or
	// it has no password, or is disabled.
	GetPassword(context.Context, model.AccountRef) (Password, error)

	// StartSession signs somebody in, unless the hash of their password is no
	// longer the one given. In that case it fails with model.ErrBadSecret.
	StartSession(ctx context.Context, s Session, password string) error

	// UseSession returns the account that a session belongs to, and whether its
	// password is a temporary one. It fails with model.ErrNoSession if the
	// session has ended, or the account can no longer sign in.
	UseSession(ctx context.Context, hash [32]byte, now time.Time, limits SessionLimits) (Account, bool, error)

	// EndSession signs somebody out. It does nothing if that was done already.
	EndSession(ctx context.Context, hash [32]byte) error

	// PruneSessions forgets the sessions that are over.
	PruneSessions(ctx context.Context, now time.Time, limits SessionLimits) error

	// AuthenticateCertificate returns the account that a certificate belongs
	// to, and records when it expires. One that is registered itself belongs to
	// that account, whatever its subject.
	//
	// It fails with model.ErrUnknownCertificate if there is no such account, or
	// it is disabled, and with model.ErrAmbiguousCertificate if there are
	// several. It also returns the ID of the credential.
	AuthenticateCertificate(context.Context, Presented) (Account, string, error)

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
	// a channel, and model.ErrAmbiguousPublisher if a target must name one; with
	// model.ErrClosed if a channel or the only suitable publisher is at an end;
	// with model.ErrTooLarge or model.ErrName if a channel does not take such a
	// file; and with model.ErrDamaged. Repeating a request also fails with
	// model.ErrPublishedDifferently if a message was withdrawn since.
	Publish(context.Context, PublishRequest) (Publication, error)

	// Preview returns the name that a file would have if it were published. It
	// fails for the same reasons, as far as the name and the channel go.
	Preview(ctx context.Context, by model.AccountRef, to Target, name string, at time.Time) (string, error)

	// Pending lists what a subscription has yet to acknowledge, oldest first.
	// In a queue, that is what nobody has claimed. For a courtesy subscription, it
	// is all that it can see. If after is not empty, it starts after the message
	// with that ID.
	// It fails with model.ErrNotSubscriber if the account may not collect, and
	// model.ErrClosed if the subscription has ended or the channel is archived;
	// and with model.ErrNotFound if there is no record of the message after.
	Pending(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, after string, limit int) ([]Pending, error)

	// Fetch returns a message so that its content can be collected, and records
	// the time. Messages already acknowledged can be fetched again until their
	// content is given up. It fails as Acknowledge does, except that there is no
	// fingerprint to be wrong, and with model.ErrDamaged.
	//
	// Both fail with model.ErrClaimFirst if the subscription is a queue, or was
	// one when the message was claimed.
	Fetch(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, at time.Time) (Pending, error)

	// Acknowledge records that a message was received. Repeating it is
	// harmless. It fails with model.ErrMismatch if the fingerprint is not that
	// of the message, model.ErrSettled if the delivery was missed or
	// cancelled, model.ErrCourtesy if the subscription is one, and otherwise as
	// Pending does.
	Acknowledge(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, fp model.Fingerprint, at time.Time) error

	// Claim moves the oldest message in a queue to an account's work area. If
	// there is none, it returns false. However many claims are made at once, no
	// message goes to two of them. It fails with model.ErrNotQueue if the
	// subscription is not a queue, and otherwise as Pending does.
	Claim(context.Context, Claim) (Work, bool, error)

	// Work lists an account's work area, oldest claim first.
	Work(ctx context.Context, by model.AccountRef, limit int) ([]Work, error)

	// Claimed lists the unfinished work of a subscription, whoever has it,
	// oldest claim first. Subscribers and managers may ask. For anyone
	// else it fails with model.ErrNotSubscriber.
	Claimed(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, limit int) ([]Work, error)

	// FetchWork returns an item in an account's work area so that its content
	// can be collected, and records the time. It fails with model.ErrNotFound
	// if the item is not there, with model.ErrNotSubscriber if the account is no
	// longer a subscriber, and with model.ErrDamaged.
	FetchWork(ctx context.Context, by model.AccountRef, item string, at time.Time) (Work, error)

	// FinishWork removes an item from an account's work area, and acknowledges
	// the message. Repeating it is harmless. It fails with model.ErrNotFound if
	// the item is not there, as when the message was queued again; and with
	// model.ErrMismatch if fp is neither nil nor that of the message; and with
	// model.ErrSettled if the content was given up, or the delivery cancelled,
	// first.
	FinishWork(ctx context.Context, by model.AccountRef, item string, fp *model.Fingerprint, at time.Time) error

	// Requeue puts a message, claimed or finished, back in its queue, in its
	// original place. Normally that is the front. Whoever had claimed it no
	// longer has. If it is in the queue already, nothing happens.
	//
	// Subscribers and managers may do so. It fails with
	// model.ErrNotQueue if the subscription is not a queue, unless the message
	// was claimed when it was; with model.ErrSettled if the delivery was missed
	// or cancelled, or the content was given up; and otherwise as Claimed does.
	// Its minimum retention starts again.
	Requeue(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, at time.Time) error

	// ExpireStaging empties staging areas of everything that expired at or
	// before the given time. It returns how many files each account had never
	// published, leaving out those with none.
	ExpireStaging(ctx context.Context, now time.Time) (map[model.AccountRef]int, error)

	// Shred makes every message that has reached its channel's deadline let go
	// of its content, whether or not anybody still waits for it or has claimed
	// it. Files are those that nothing else needs. It also returns the next
	// deadline that there is, or zero if there is none.
	//
	// If the caller fails to delete a file, Forgotten will find it.
	Shred(ctx context.Context, now time.Time) (Removed, time.Time, error)

	// Reclaim gives up the content of enough messages to free the given number
	// of bytes. If there are not enough to do so, it does nothing, and returns
	// false.
	//
	// Nothing goes before its minimum retention is over, even if everybody has
	// collected it. For a delivery in a queue, that starts again when it is
	// claimed, and when it is queued again.
	//
	// Beyond that, they go in the order in which they are due. One that nobody
	// is owed any longer is due at the end of its minimum retention, and one that
	// somebody is still owed at its deadline. If it has no deadline, it comes
	// after all others.
	//
	// Content goes only if everything that needs it can be given up. That
	// includes messages in other channels, and staging areas. It is due when
	// the last of them is.
	Reclaim(ctx context.Context, now time.Time, bytes int64) (Removed, bool, error)

	// TakeGarbage forgets up to limit files that no message or staging area
	// needs any longer, and returns their keys, for the caller to delete.
	TakeGarbage(ctx context.Context, limit int) ([]content.Key, error)

	// Forgotten returns those of the given keys that are not in the catalogue.
	Forgotten(context.Context, []content.Key) ([]content.Key, error)

	Close() error
}
