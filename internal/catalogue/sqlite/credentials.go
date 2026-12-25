package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// orNull returns nil for an empty value, which the database stores as NULL.
func orNull(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (c *Catalogue) CreateCredential(ctx context.Context, k catalogue.Credential) error {
	if err := k.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		if err := createCredential(ctx, tx, k); err != nil {
			return err
		}
		return record(ctx, tx, k.Creation())
	})
}

func createCredential(ctx context.Context, tx *sql.Tx, k catalogue.Credential) error {
	var hash, pinned, keyHash, expires any
	t := k.Certificate
	if t == nil {
		t = &catalogue.Certificate{}
		hash = k.Hash[:]
	}
	if t.Pinned != nil {
		pinned, keyHash = t.Pinned, t.KeyHash[:]
	}
	if !t.Expires.IsZero() {
		expires = t.Expires.UnixMilli()
	}
	account, err := findAccount(ctx, tx, k.Account)
	if err != nil {
		return err
	}
	_, err = insert(ctx, tx, "the certificate is registered already", `
			INSERT INTO credentials (id, account_id, title, hash, certificate, key_hash, ca, subject, dns_name, expires_at, created_at, created_by)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		k.ID, account, k.Title, hash, pinned, keyHash, orNull(t.CA), orNull(t.Subject), orNull(t.DNSName), expires, k.Created.At.UnixMilli(), k.Created.By)
	return err
}

func (c *Catalogue) ListCredentials(ctx context.Context, r model.AccountRef) ([]catalogue.Credential, error) {
	account, err := findAccount(ctx, c.read, r)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (catalogue.Credential, error) {
		k := catalogue.Credential{Account: r}
		var hash, keyHash []byte
		var t catalogue.Certificate
		var expires sql.NullInt64
		var at int64
		err := rows.Scan(&k.ID, &k.Title, &hash, &t.Pinned, &keyHash, &t.CA, &t.Subject, &t.DNSName, &expires, &at, &k.Created.By, milli{&k.LastUsed})
		copy(k.Hash[:], hash)
		copy(t.KeyHash[:], keyHash)
		if expires.Valid {
			t.Expires = time.UnixMilli(expires.Int64)
		}
		if hash == nil {
			k.Certificate = &t
		}
		k.Created.At = time.UnixMilli(at)
		return k, err
	}, `SELECT id, title, hash, certificate, key_hash, coalesce(ca, ''), coalesce(subject, ''), coalesce(dns_name, ''), expires_at, created_at, created_by, used_at
	    FROM credentials WHERE account_id = ? ORDER BY created_at, id`, account)
}

func (c *Catalogue) RevokeCredential(ctx context.Context, r model.AccountRef, id string, by catalogue.Created) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r)
		if err != nil {
			return err
		}
		k := catalogue.Credential{Account: r, ID: id}
		var secret bool
		err = tx.QueryRowContext(ctx, "DELETE FROM credentials WHERE account_id = ? AND id = ? RETURNING title, hash IS NOT NULL", account, id).Scan(&k.Title, &secret)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: credential %s", model.ErrNotFound, id)
		} else if err != nil {
			return err
		}
		if !secret {
			k.Certificate = &catalogue.Certificate{}
		}
		return record(ctx, tx, k.Revocation(by))
	})
}

func (c *Catalogue) Authenticate(ctx context.Context, r model.AccountRef, hash [32]byte) (catalogue.Account, string, error) {
	var id string
	a, err := one(ctx, c.read, "", func(rows *sql.Rows) (catalogue.Account, error) { return scanAccountAfter(rows, &id) },
		"SELECT k.id, "+accountColumns+` JOIN credentials k ON k.account_id = a.id
		WHERE g.name = ? AND a.name = ? AND a.disabled = 0 AND k.hash = ?`, r.Group, r.Account, hash[:])
	if errors.Is(err, model.ErrNotFound) {
		err = model.ErrBadSecret
	}
	return a, id, err
}

func (c *Catalogue) AuthenticateCertificate(ctx context.Context, p catalogue.Presented) (catalogue.Account, string, error) {
	var none catalogue.Account
	cas, err := json.Marshal(append([]string{}, p.CAs...)) // not null
	if err != nil {
		return none, "", err
	}
	names, err := json.Marshal(append([]string{}, p.DNSNames...))
	if err != nil {
		return none, "", err
	}
	type match struct {
		id      string
		account int64
		stale   bool
	}
	// If the certificate itself is registered, nothing else about it matters.
	found, err := collect(ctx, c.read, func(rows *sql.Rows) (m match, err error) { return m, rows.Scan(&m.id, &m.account, &m.stale) }, `
		WITH matches AS (
			SELECT * FROM credentials WHERE key_hash = ?1
			UNION ALL
			SELECT * FROM credentials WHERE ca IN (SELECT value FROM json_each(?2)) AND (subject = ?3 OR dns_name IN (SELECT value FROM json_each(?4)))
			AND NOT EXISTS (SELECT 1 FROM credentials WHERE key_hash = ?1)
		)
		SELECT id, account_id, expires_at IS NOT ?5 AND coalesce(expires_as_of, 0) <= ?6 FROM matches`,
		p.KeyHash[:], string(cas), p.Subject, string(names), p.Expires.UnixMilli(), p.At.Add(-catalogue.CertificateNews).UnixMilli())
	if err != nil {
		return none, "", err
	} else if len(found) == 0 {
		return none, "", model.ErrUnknownCertificate
	}
	for _, m := range found[1:] {
		if m.account != found[0].account {
			return none, "", model.ErrAmbiguousCertificate
		}
	}
	a, err := one(ctx, c.read, "", scanAccount, selectAccount+"WHERE a.id = ? AND a.disabled = 0", found[0].account)
	if errors.Is(err, model.ErrNotFound) {
		return none, "", model.ErrUnknownCertificate
	} else if err != nil {
		return none, "", err
	}
	for _, m := range found {
		if !m.stale {
			continue
		}
		err := c.change(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE credentials SET expires_at = ?, expires_as_of = ? WHERE id = ?", p.Expires.UnixMilli(), p.At.UnixMilli(), m.id)
			return err
		})
		if err != nil {
			return none, "", err
		}
	}
	return a, found[0].id, nil
}
