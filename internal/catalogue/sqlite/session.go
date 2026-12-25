package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) SetPassword(ctx context.Context, r model.AccountRef, p catalogue.Password, keep [32]byte) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r)
		if err != nil {
			return err
		}
		var kind catalogue.Kind
		if err := tx.QueryRowContext(ctx, "SELECT kind FROM accounts WHERE id = ?", account).Scan(&kind); err != nil {
			return err
		} else if kind != catalogue.Person {
			return fmt.Errorf("%w: %s", model.ErrNotPerson, r)
		}
		var expires any
		if !p.Expires.IsZero() {
			expires = p.Expires.UnixMilli()
		}
		if _, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO passwords (account_id, hash, temporary, expires_at, changed_at, changed_by) VALUES (?, ?, ?, ?, ?, ?)",
			account, p.Hash, p.Temporary, expires, p.Changed.At.UnixMilli(), p.Changed.By); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ? AND hash <> ?", account, keep[:]); err != nil {
			return err
		}
		return record(ctx, tx, catalogue.PasswordEvent(r, p))
	})
}

func (c *Catalogue) GetPassword(ctx context.Context, r model.AccountRef) (p catalogue.Password, err error) {
	err = c.read.QueryRowContext(ctx, `
		SELECT p.hash, p.temporary, p.expires_at, p.changed_at, p.changed_by
		FROM passwords p JOIN accounts a ON a.id = p.account_id JOIN groups g ON g.id = a.group_id
		WHERE g.name = ? AND a.name = ? AND a.disabled = 0`, r.Group, r.Account).Scan(&p.Hash, &p.Temporary, milli{&p.Expires}, milli{&p.Changed.At}, &p.Changed.By)
	if errors.Is(err, sql.ErrNoRows) {
		return p, model.ErrBadSecret
	}
	return p, err
}

func (c *Catalogue) StartSession(ctx context.Context, s catalogue.Session, password string) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `
			INSERT INTO sessions (hash, account_id, started_at, used_at)
			SELECT ?, a.id, ?, ? FROM accounts a JOIN groups g ON g.id = a.group_id JOIN passwords p ON p.account_id = a.id
			WHERE g.name = ? AND a.name = ? AND a.disabled = 0 AND p.hash = ?`,
			s.Hash[:], s.Started.UnixMilli(), s.Started.UnixMilli(), s.Account.Group, s.Account.Account, password)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return model.ErrBadSecret
		}
		return record(ctx, tx, s.Creation())
	})
}

func (c *Catalogue) UseSession(ctx context.Context, hash [32]byte, now time.Time, limits catalogue.SessionLimits) (catalogue.Account, bool, error) {
	var temporary bool
	var used int64
	a, err := one(ctx, c.read, "", func(rows *sql.Rows) (catalogue.Account, error) { return scanAccountAfter(rows, &temporary, &used) },
		"SELECT p.temporary, s.used_at, "+accountColumns+` JOIN sessions s ON s.account_id = a.id JOIN passwords p ON p.account_id = a.id
		WHERE s.hash = ? AND a.disabled = 0 AND s.used_at > ? AND s.started_at > ?`, hash[:], now.Add(-limits.Idle).UnixMilli(), now.Add(-limits.Total).UnixMilli())
	if errors.Is(err, model.ErrNotFound) {
		return a, false, model.ErrNoSession
	} else if err != nil {
		return a, false, err
	}
	if now.UnixMilli()-used >= catalogue.SessionNews.Milliseconds() {
		err = c.change(ctx, func(tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, "UPDATE sessions SET used_at = max(used_at, ?) WHERE hash = ?", now.UnixMilli(), hash[:])
			return err
		})
	}
	return a, temporary, err
}

func (c *Catalogue) EndSession(ctx context.Context, hash [32]byte) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE hash = ?", hash[:])
		return err
	})
}

func (c *Catalogue) PruneSessions(ctx context.Context, now time.Time, limits catalogue.SessionLimits) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE used_at <= ? OR started_at <= ?", now.Add(-limits.Idle).UnixMilli(), now.Add(-limits.Total).UnixMilli())
		return err
	})
}

// signOut ends what an account can no longer have, when it was disabled or is no
// longer a person's.
func signOut(ctx context.Context, tx *sql.Tx, account int64, a catalogue.Account) error {
	if a.Disabled || a.Kind != catalogue.Person {
		if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE account_id = ?", account); err != nil {
			return err
		}
	}
	if a.Kind != catalogue.Person {
		if _, err := tx.ExecContext(ctx, "DELETE FROM passwords WHERE account_id = ?", account); err != nil {
			return err
		}
	}
	return nil
}
