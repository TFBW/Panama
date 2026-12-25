package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// secretPrefix lets people, and tools that look for leaked secrets, recognise
// one of ours.
const secretPrefix = "panama_"

// NewSecret gives an account a new secret and returns it, with its record. The
// secret cannot be recovered afterwards, because only its hash is kept.
//
// The hash is a plain, fast one. That would be wrong for a password, which can
// be guessed, but these have at least 128 bits of chance in them.
func (s *Storage) NewSecret(ctx context.Context, a model.AccountRef, title, by string) (catalogue.Credential, string, error) {
	secret := secretPrefix + rand.Text()
	now := s.Now()
	record := catalogue.Credential{
		Account: a, ID: catalogue.NewID(now), Title: title, Hash: sha256.Sum256([]byte(secret)),
		Created: catalogue.Created{At: now, By: by},
	}
	return record, secret, s.Catalogue.CreateCredential(ctx, record)
}

// AddCertificate registers a certificate to an account.
func (s *Storage) AddCertificate(ctx context.Context, a model.AccountRef, title, by string, c *catalogue.Certificate) (catalogue.Credential, error) {
	now := s.Now()
	record := catalogue.Credential{Account: a, ID: catalogue.NewID(now), Title: title, Certificate: c, Created: catalogue.Created{At: now, By: by}}
	return record, s.Catalogue.CreateCredential(ctx, record)
}

// Authenticate returns the account that a secret belongs to. It fails with
// model.ErrBadSecret if it is not the one named.
func (s *Storage) Authenticate(ctx context.Context, a model.AccountRef, secret string) (catalogue.Account, error) {
	account, id, err := s.Catalogue.Authenticate(ctx, a, sha256.Sum256([]byte(secret)))
	if err == nil {
		s.sawAccount(account.AccountRef, id)
	}
	return account, err
}

// AuthenticateCertificate returns the account that a certificate belongs to. It
// fails as the catalogue does.
func (s *Storage) AuthenticateCertificate(ctx context.Context, p catalogue.Presented) (catalogue.Account, error) {
	account, id, err := s.Catalogue.AuthenticateCertificate(ctx, p)
	if err == nil {
		s.sawAccount(account.AccountRef, id)
	}
	return account, err
}
