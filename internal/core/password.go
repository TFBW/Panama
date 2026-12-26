package core

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// Passwords are for people with browsers. Unlike a secret, a password can be
// guessed, so checking one is slow on purpose, and few are checked at a time.

const (
	// MinPassword and MaxPassword are in characters and bytes.
	MinPassword = 12
	MaxPassword = 200

	// TemporaryLife is how long a password that Panama chose can be used.
	TemporaryLife = 7 * 24 * time.Hour

	passwordMethod = "pbkdf2-sha256"
)

// hashing limits how many passwords are checked at once, so that a flood of
// them leaves some of the machine for everything else.
var hashing = make(chan struct{}, 2)

func derive(ctx context.Context, password string, salt []byte, rounds int) ([]byte, error) {
	select {
	case hashing <- struct{}{}:
		defer func() { <-hashing }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return pbkdf2.Key(sha256.New, password, salt, rounds, 32)
}

func (s *Storage) hashPassword(ctx context.Context, password string) (string, error) {
	salt := make([]byte, 16)
	rand.Read(salt)
	key, err := derive(ctx, password, salt, s.Settings.PasswordRounds)
	e := base64.RawStdEncoding
	return fmt.Sprintf("%s$%d$%s$%s", passwordMethod, s.Settings.PasswordRounds, e.EncodeToString(salt), e.EncodeToString(key)), err
}

// rightPassword reports whether a password has a hash that hashPassword made.
func rightPassword(ctx context.Context, password, hash string) (bool, error) {
	p := strings.Split(hash, "$")
	if len(p) != 4 || p[0] != passwordMethod {
		return false, errors.New("a password was stored in a way that is not known")
	}
	rounds, err1 := strconv.Atoi(p[1])
	salt, err2 := base64.RawStdEncoding.DecodeString(p[2])
	want, err3 := base64.RawStdEncoding.DecodeString(p[3])
	if err := errors.Join(err1, err2, err3); err != nil {
		return false, err
	}
	got, err := derive(ctx, password, salt, rounds)
	return subtle.ConstantTimeCompare(got, want) == 1, err
}

func checkPassword(a model.AccountRef, password string) error {
	const field = "new"
	distinct := map[rune]bool{}
	for _, r := range password {
		distinct[r] = true
	}
	switch {
	case !utf8.ValidString(password):
		return model.InvalidField(field, "the password must be text")
	case utf8.RuneCountInString(password) < MinPassword:
		return model.InvalidField(field, "the password must have at least %d characters; a few unrelated words will do", MinPassword)
	case len(password) > MaxPassword:
		return model.InvalidField(field, "the password can have at most %d bytes", MaxPassword)
	case len(distinct) < 5:
		return model.InvalidField(field, "the password repeats itself too much")
	case strings.Contains(strings.ToLower(password), strings.ToLower(a.Account)) && len(password) < len(a.Account)+MinPassword:
		return model.InvalidField(field, "the password is too much like the name of the account")
	}
	return nil
}

// ResetPassword gives a person a temporary password, and ends their sessions.
func (s *Storage) ResetPassword(ctx context.Context, a model.AccountRef, by string) (password string, expires time.Time, err error) {
	t := rand.Text() // 5 bits to a character
	password = strings.Join([]string{t[:4], t[4:8], t[8:12], t[12:16]}, "-")
	hash, err := s.hashPassword(ctx, password)
	if err != nil {
		return "", expires, err
	}
	now := s.Now()
	expires = now.Add(TemporaryLife)
	return password, expires, s.Catalogue.SetPassword(ctx, a, catalogue.Password{Hash: hash, Temporary: true, Expires: expires, Changed: catalogue.Created{At: now, By: by}}, [32]byte{})
}

// ChangePassword sets the password that a person chose, and ends all of their
// sessions but the one given.
func (s *Storage) ChangePassword(ctx context.Context, a model.AccountRef, password string, session string) error {
	if err := checkPassword(a, password); err != nil {
		return err
	}
	hash, err := s.hashPassword(ctx, password)
	if err != nil {
		return err
	}
	return s.Catalogue.SetPassword(ctx, a, catalogue.Password{Hash: hash, Changed: catalogue.Created{At: s.Now(), By: a.String()}}, sha256.Sum256([]byte(session)))
}

// CheckPassword returns the hash of an account's password if it is the one
// given. Otherwise it fails with model.ErrBadSecret, and takes as long about it
// whether or not there is such an account.
func (s *Storage) CheckPassword(ctx context.Context, a model.AccountRef, password string) (catalogue.Password, error) {
	if len(password) > MaxPassword {
		password = ""
	}
	p, err := s.Catalogue.GetPassword(ctx, a)
	if errors.Is(err, model.ErrBadSecret) {
		if _, err := derive(ctx, password, make([]byte, 16), s.Settings.PasswordRounds); err != nil {
			return p, err
		}
		return p, model.ErrBadSecret
	} else if err != nil {
		return p, err
	}
	if ok, err := rightPassword(ctx, password, p.Hash); err != nil {
		return p, err
	} else if !ok {
		return p, model.ErrBadSecret
	}
	if !p.Expires.IsZero() && !s.Now().Before(p.Expires) {
		return p, model.ErrExpiredPassword
	}
	return p, nil
}

// SignIn starts a session, and returns its ID, for a cookie.
func (s *Storage) SignIn(ctx context.Context, a model.AccountRef, password, from string) (string, error) {
	p, err := s.CheckPassword(ctx, a, password)
	if err != nil {
		return "", err
	}
	id := rand.Text()
	return id, s.Catalogue.StartSession(ctx, catalogue.Session{Account: a, Hash: sha256.Sum256([]byte(id)), Started: s.Now(), From: from}, p.Hash)
}

// Session returns whose a session is, and whether all they can do is to choose a
// password. It fails with model.ErrNoSession.
func (s *Storage) Session(ctx context.Context, id string) (catalogue.Account, bool, error) {
	a, temporary, err := s.Catalogue.UseSession(ctx, sha256.Sum256([]byte(id)), s.Now(), s.Settings.Sessions)
	if err == nil {
		s.sawAccount(a.AccountRef, "")
	}
	return a, temporary, err
}

// SignOut ends a session.
func (s *Storage) SignOut(ctx context.Context, id string) error {
	return s.Catalogue.EndSession(ctx, sha256.Sum256([]byte(id)))
}
