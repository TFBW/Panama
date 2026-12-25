package catalogue

import (
	"time"

	"github.com/TFBW/Panama/internal/model"
)

// Password is what is known about a person's password. Only people have one.
type Password struct {
	Hash      string    // slow to compute, and in a form of its own
	Temporary bool      // chosen by Panama, and good only for choosing another
	Expires   time.Time // of a temporary one; otherwise zero
	Changed   Created
}

// Session is what a browser holds after somebody signed in.
type Session struct {
	Account model.AccountRef
	Hash    [32]byte // of its ID, which is itself not kept
	Started time.Time
	From    string // the network address
}

// SessionLimits are how long a session lasts.
type SessionLimits struct {
	Idle  time.Duration // without any use
	Total time.Duration
}

// SessionNews is how old the record of a session's latest use may become, so
// that not every request has to be written down.
const SessionNews = time.Minute

func (p Password) event(a model.AccountRef) Event {
	kind := "password.changed"
	if p.Temporary {
		kind = "password.reset"
	}
	return audited(kind, a.Group, a.String(), p.Changed, nil)
}

// PasswordEvent is for when a password is set.
func PasswordEvent(a model.AccountRef, p Password) Event { return p.event(a) }

// Creation is for when somebody signs in.
func (s Session) Creation() Event {
	return audited("session.started", s.Account.Group, s.Account.String(), Created{At: s.Started, By: s.Account.String()}, Data{"from": s.From})
}
