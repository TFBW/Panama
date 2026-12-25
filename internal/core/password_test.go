package core_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

func TestPasswords(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		s.Settings.PasswordRounds = 1000
		now := time.Now()
		s.Now = func() time.Time { return now }
		alice := model.AccountRef{Group: "isp", Account: "alice"}
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		must(s.Catalogue.CreateAccount(ctx, catalogue.Account{AccountRef: alice, Kind: catalogue.Person, Created: catalogue.Created{At: now, By: "x"}}))
		refused := func(what, password string, want error) {
			t.Helper()
			if id, err := s.SignIn(ctx, alice, password, ""); !errors.Is(err, want) || id != "" {
				t.Errorf("%s: SignIn = %q, %v; want %v", what, id, err, want)
			}
		}
		refused("no password yet", "", model.ErrBadSecret)
		if _, _, err := s.ResetPassword(ctx, site, "x"); !errors.Is(err, model.ErrNotPerson) {
			t.Errorf("a system: %v", err)
		}
		first, expires, err := s.ResetPassword(ctx, alice, "it/boss")
		must(err)
		if len(first) != 19 || !expires.Equal(now.Add(core.TemporaryLife)) {
			t.Errorf("a temporary password like %q, until %s", first, expires)
		}
		second, _, err := s.ResetPassword(ctx, alice, "it/boss")
		must(err)
		refused("the one before", first, model.ErrBadSecret)
		id, err := s.SignIn(ctx, alice, second, "")
		must(err)
		if a, temporary, err := s.Session(ctx, id); a.AccountRef != alice || !temporary || err != nil {
			t.Errorf("Session = %v, %v, %v", a, temporary, err)
		}
		now = expires
		refused("too late", second, model.ErrExpiredPassword)
		refused("too late, and wrong", first, model.ErrBadSecret)
		now = expires.Add(-time.Second)

		id, err = s.SignIn(ctx, alice, second, "")
		must(err)
		for what, p := range map[string]string{
			"short": "elevenchars", "long": strings.Repeat("abcdefgh", 26), "dull": "abababababababab", "not text": "abcdefghijkl\xff", "the name": "Alice-1234567",
		} {
			var f *model.FieldError
			if err := s.ChangePassword(ctx, alice, p, id); !errors.As(err, &f) || f.Field != "new" {
				t.Errorf("%s: %v", what, err)
			}
		}
		const good = "zwölf Boxkämpfer"
		must(s.ChangePassword(ctx, alice, good, id))
		if _, temporary, err := s.Session(ctx, id); temporary || err != nil {
			t.Errorf("Session = %v, %v", temporary, err)
		}
		refused("the temporary one", second, model.ErrBadSecret)
		refused("nearly", good+" ", model.ErrBadSecret)
		refused("far too long", strings.Repeat("x", 1<<20), model.ErrBadSecret)
		other, err := s.SignIn(ctx, alice, good, "")
		must(err)
		p, err := s.Catalogue.GetPassword(ctx, alice)
		must(err)
		if !strings.HasPrefix(p.Hash, "pbkdf2-sha256$1000$") || strings.Contains(p.Hash, "Box") {
			t.Errorf("stored as %q", p.Hash)
		}
		// More work for new ones must not spoil the old.
		s.Settings.PasswordRounds = 2000
		must(s.SignOut(ctx, other))
		if _, _, err := s.Session(ctx, other); !errors.Is(err, model.ErrNoSession) {
			t.Errorf("after signing out: %v", err)
		}
		if _, err := s.SignIn(ctx, alice, good, ""); err != nil {
			t.Error(err)
		}
		now = now.Add(9 * time.Hour)
		if _, err := s.Tidy(ctx); err != nil {
			t.Error(err)
		}
		if _, _, err := s.Session(ctx, id); !errors.Is(err, model.ErrNoSession) {
			t.Errorf("after 9 hours: %v", err)
		}
	})
	if core.DefaultSettings.PasswordRounds < 600_000 {
		t.Error("checking a password is too easy")
	}
}

// How long it takes must not say whether there is such an account.
func TestNobodyTakesAsLong(t *testing.T) {
	each(t, func(t *testing.T, s *core.Storage) {
		s.Settings.PasswordRounds = 200_000
		start := time.Now()
		if _, err := s.CheckPassword(ctx, model.AccountRef{Group: "isp", Account: "nobody"}, "x"); !errors.Is(err, model.ErrBadSecret) {
			t.Error(err)
		}
		if took := time.Since(start); took < 5*time.Millisecond {
			t.Errorf("it took only %s", took)
		}
	})
}
