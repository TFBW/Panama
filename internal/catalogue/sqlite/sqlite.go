// Package sqlite keeps the catalogue in an SQLite database.
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Catalogue is a catalogue.Catalogue.
//
// SQLite allows many readers but one writer. All writes share a connection, so
// they queue here in order instead of competing for a lock in the database.
type Catalogue struct{ read, write *sql.DB }

var _ catalogue.Catalogue = (*Catalogue)(nil)

// Open opens a database file, creating it or bringing it up to date if need be.
//
// The file should be in a directory that only its owner can enter. The database
// and its log are private, but the small index beside them, ending in "-shm",
// is not. It holds none of the data, but another user could interfere by
// locking it.
func Open(ctx context.Context, path string) (*Catalogue, error) {
	// Create the file first, so that nobody else can ever read it.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}

	// With a write-ahead log, "FULL" is what makes a commit survive a power
	// failure. The more usual "NORMAL" does not.
	//
	// "modeof" gives the log the same permissions as the database. SQLite does
	// not decode "+" as a space.
	base := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)" +
		"&modeof=" + strings.ReplaceAll(url.QueryEscape(path), "+", "%20")
	c := &Catalogue{}
	if c.write, err = sql.Open("sqlite3", base+"&_txlock=immediate"); err != nil {
		return nil, err
	}
	c.write.SetMaxOpenConns(1)
	if err := c.migrate(ctx); err != nil {
		return nil, errors.Join(err, c.write.Close())
	}
	if c.read, err = sql.Open("sqlite3", base+"&_pragma=query_only(1)"); err != nil {
		return nil, errors.Join(err, c.write.Close())
	}
	n := max(4, runtime.NumCPU())
	c.read.SetMaxOpenConns(n)
	c.read.SetMaxIdleConns(n)
	return c, nil
}

func (c *Catalogue) Close() error { return errors.Join(c.read.Close(), c.write.Close()) }

func (c *Catalogue) migrate(ctx context.Context) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		var version int
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
			return err
		}
		if version > len(migrations) {
			return fmt.Errorf("the database is from a newer version of Panama (schema %d; this version knows %d)", version, len(migrations))
		}
		for ; version < len(migrations); version++ {
			if _, err := tx.ExecContext(ctx, migrations[version]); err != nil {
				return fmt.Errorf("updating database to schema %d: %w", version+1, err)
			}
		}
		_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", version))
		return err
	})
}

// change runs fn in a transaction that is committed only if fn succeeds.
func (c *Catalogue) change(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := c.write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		return errors.Join(err, tx.Rollback())
	}
	return tx.Commit()
}

// querier is a database or a transaction.
type querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// find gets the ID of something, or fails with model.ErrNotFound.
func find(ctx context.Context, q querier, what fmt.Stringer, query string, args ...any) (id int64, err error) {
	err = q.QueryRowContext(ctx, query, args...).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("%w: %s", model.ErrNotFound, what)
	}
	return id, err
}

type label string

func (l label) String() string { return string(l) }

func findGroup(ctx context.Context, q querier, name string) (int64, error) {
	return find(ctx, q, label("group "+name), "SELECT id FROM groups WHERE name = ?", name)
}

func findAccount(ctx context.Context, q querier, r model.AccountRef) (int64, error) {
	return find(ctx, q, label("account "+r.String()),
		"SELECT a.id FROM accounts a JOIN groups g ON g.id = a.group_id WHERE g.name = ? AND a.name = ?", r.Group, r.Account)
}

func findChannel(ctx context.Context, q querier, r model.ChannelRef) (int64, error) {
	return find(ctx, q, label("channel "+r.String()),
		"SELECT c.id FROM channels c JOIN groups g ON g.id = c.group_id WHERE g.name = ? AND c.name = ?", r.Group, r.Channel)
}

// insert adds a row, reporting a name already taken as model.ErrExists.
func insert(ctx context.Context, tx *sql.Tx, what string, query string, args ...any) (int64, error) {
	res, err := tx.ExecContext(ctx, query, args...)
	if errors.Is(err, sqlite3.CONSTRAINT_UNIQUE) {
		return 0, fmt.Errorf("%w: %s", model.ErrExists, what)
	} else if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (c *Catalogue) CreateGroup(ctx context.Context, g catalogue.Group) error {
	if err := g.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		_, err := insert(ctx, tx, "group "+g.Name,
			"INSERT INTO groups (name, title, created_at, created_by) VALUES (?, ?, ?, ?)",
			g.Name, g.Title, g.Created.At.UnixMilli(), g.Created.By)
		return err
	})
}

func (c *Catalogue) CreateAccount(ctx context.Context, a catalogue.Account) error {
	if err := a.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		group, err := findGroup(ctx, tx, a.Group)
		if err != nil {
			return err
		}
		_, err = insert(ctx, tx, "account "+a.String(),
			"INSERT INTO accounts (group_id, name, title, created_at, created_by) VALUES (?, ?, ?, ?, ?)",
			group, a.Account, a.Title, a.Created.At.UnixMilli(), a.Created.By)
		return err
	})
}

func (c *Catalogue) CreateChannel(ctx context.Context, ch catalogue.Channel) error {
	if err := ch.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		group, err := findGroup(ctx, tx, ch.Group)
		if err != nil {
			return err
		}
		_, err = insert(ctx, tx, "channel "+ch.String(),
			`INSERT INTO channels (group_id, name, title, purpose, team, contact, created_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			group, ch.Channel, ch.Title, ch.Purpose, ch.Team, ch.Contact, ch.Created.At.UnixMilli(), ch.Created.By)
		return err
	})
}

func (c *Catalogue) CreatePublisher(ctx context.Context, p catalogue.Publisher) error {
	if err := p.Check(); err != nil {
		return err
	}
	return c.createRelation(ctx, "publisher", p.ChannelRef, p.Publisher, "publisher "+p.String(), p.About, p.Accounts, p.Created)
}

func (c *Catalogue) CreateSubscription(ctx context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	return c.createRelation(ctx, "subscription", s.ChannelRef, s.Subscription, "subscription "+s.String(), s.About, s.Accounts, s.Created)
}

func (c *Catalogue) CreateSecret(ctx context.Context, s catalogue.Secret) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, s.Account)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO secrets (id, account_id, title, hash, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?)",
			s.ID, account, s.Title, s.Hash[:], s.Created.At.UnixMilli(), s.Created.By)
		return err
	})
}

func (c *Catalogue) Authenticate(ctx context.Context, a model.AccountRef, hash [32]byte) error {
	var ok bool
	err := c.read.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM secrets s JOIN accounts a ON a.id = s.account_id JOIN groups g ON g.id = a.group_id
		WHERE g.name = ? AND a.name = ? AND s.hash = ?)`, a.Group, a.Account, hash[:]).Scan(&ok)
	if err == nil && !ok {
		err = model.ErrBadSecret
	}
	return err
}

func (c *Catalogue) IsPublisher(ctx context.Context, a model.AccountRef) (ok bool, err error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return false, err
	}
	err = c.read.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM publisher_accounts WHERE account_id = ?)", account).Scan(&ok)
	return ok, err
}

// createRelation adds a publisher or a subscription, whose tables are alike.
func (c *Catalogue) createRelation(ctx context.Context, kind string, ch model.ChannelRef, name, what string, a catalogue.About, accounts []model.AccountRef, by catalogue.Created) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		channel, err := findChannel(ctx, tx, ch)
		if err != nil {
			return err
		}
		id, err := insert(ctx, tx, what,
			"INSERT INTO "+kind+`s (channel_id, name, title, purpose, team, contact, created_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			channel, name, a.Title, a.Purpose, a.Team, a.Contact, by.At.UnixMilli(), by.By)
		if err != nil {
			return err
		}
		for _, r := range accounts {
			account, err := findAccount(ctx, tx, r)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+kind+"_accounts VALUES (?, ?)", id, account); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *Catalogue) Stage(ctx context.Context, r catalogue.StageRequest, key content.Key) (surplus content.Key, err error) {
	if err := r.Check(); err != nil {
		return "", err
	}
	if fp, err := key.Fingerprint(); err != nil {
		return "", err
	} else if fp != r.Fingerprint {
		return "", fmt.Errorf("%w: key %q is for another file", model.ErrInvalid, key)
	}
	err = c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r.Account)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "INSERT INTO blobs VALUES (?, ?) ON CONFLICT (fingerprint) DO NOTHING", r.Fingerprint.String(), key)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			surplus = key
		}
		return stage(ctx, tx, account, r, true)
	})
	if err != nil {
		return "", err
	}
	return surplus, nil
}

// stage adds or refreshes a staging entry. An entry already published is
// replaced, so that it gets a new ID and is no longer tied to the messages
// that came from it.
func stage(ctx context.Context, tx *sql.Tx, account int64, r catalogue.StageRequest, uploaded bool) error {
	fp := r.Fingerprint.String()
	if _, err := tx.ExecContext(ctx, "DELETE FROM staging WHERE account_id = ? AND fingerprint = ? AND published = 1", account, fp); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx,
		`INSERT INTO staging (account_id, fingerprint, name, uploaded, updated_at, expires_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (account_id, fingerprint) DO UPDATE
		 SET name = excluded.name, uploaded = max(uploaded, excluded.uploaded), updated_at = excluded.updated_at, expires_at = excluded.expires_at`,
		account, fp, r.Name, uploaded, r.At.UnixMilli(), r.Expires.UnixMilli())
	return err
}

func (c *Catalogue) StageHeld(ctx context.Context, r catalogue.StageRequest, s catalogue.Shortcut) (held bool, err error) {
	if err := r.Check(); err != nil {
		return false, err
	}
	err = c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r.Account)
		if err != nil {
			return err
		}
		var own bool
		if held, own, err = isHeld(ctx, tx, account, r.Account.Group, r.Fingerprint, s); err != nil || !held {
			return err
		}
		return stage(ctx, tx, account, r, own)
	})
	return held && err == nil, err
}

func (c *Catalogue) IsHeld(ctx context.Context, a model.AccountRef, fp model.Fingerprint, s catalogue.Shortcut) (bool, error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return false, err
	}
	held, _, err := isHeld(ctx, c.read, account, a.Group, fp, s)
	return held, err
}

// isHeld decides whether an account need not upload a file. It also returns
// whether the account has uploaded the file itself.
func isHeld(ctx context.Context, q querier, account int64, group string, fp model.Fingerprint, s catalogue.Shortcut) (held, own bool, err error) {
	var exists, staged, inGroup bool
	err = q.QueryRowContext(ctx, `
		SELECT
			EXISTS (SELECT 1 FROM blobs WHERE fingerprint = ?1),
			EXISTS (SELECT 1 FROM staging WHERE fingerprint = ?1 AND account_id = ?2 AND published = 0),
			EXISTS (SELECT 1 FROM staging WHERE fingerprint = ?1 AND account_id = ?2 AND uploaded = 1)
			OR EXISTS (SELECT 1 FROM messages WHERE fingerprint = ?1 AND account_id = ?2 AND uploaded = 1),
			EXISTS (SELECT 1 FROM staging s JOIN accounts a ON a.id = s.account_id JOIN groups g ON g.id = a.group_id
			        WHERE s.fingerprint = ?1 AND g.name = ?3)
			OR EXISTS (SELECT 1 FROM messages m JOIN channels c ON c.id = m.channel_id JOIN groups g ON g.id = c.group_id
			           WHERE m.fingerprint = ?1 AND g.name = ?3)`,
		fp.String(), account, group).Scan(&exists, &staged, &own, &inGroup)
	if err != nil || !exists {
		return false, own, err
	}
	return staged || s == catalogue.ShortcutServer || s == catalogue.ShortcutGroup && (own || inGroup), own, nil
}

func (c *Catalogue) Staged(ctx context.Context, r model.AccountRef) ([]catalogue.StagedFile, error) {
	account, err := findAccount(ctx, c.read, r)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (f catalogue.StagedFile, err error) {
		var fp string
		var updated, expires int64
		if err := rows.Scan(&fp, &f.Name, &updated, &expires, &f.Published); err != nil {
			return f, err
		}
		f.Updated = time.UnixMilli(updated)
		f.Expires = time.UnixMilli(expires)
		f.Fingerprint, err = model.ParseFingerprint(fp)
		return f, err
	}, "SELECT fingerprint, name, updated_at, expires_at, published FROM staging WHERE account_id = ? ORDER BY id", account)
}

func (c *Catalogue) Unstage(ctx context.Context, r model.AccountRef, fp model.Fingerprint) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM staging WHERE account_id = ? AND fingerprint = ? AND published = 0", account, fp.String())
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return fmt.Errorf("%w: %s is not in staging", model.ErrNotFound, fp)
		}
		return nil
	})
}

func (c *Catalogue) Publish(ctx context.Context, r catalogue.PublishRequest) (p catalogue.Publication, err error) {
	if err := r.Check(); err != nil {
		return p, err
	}
	err = c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r.Account)
		if err != nil {
			return err
		}
		fp := r.Fingerprint.String()
		var staging int64
		var name string
		var uploaded, published bool
		err = tx.QueryRowContext(ctx, "SELECT id, name, uploaded, published FROM staging WHERE account_id = ? AND fingerprint = ?", account, fp).
			Scan(&staging, &name, &uploaded, &published)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s is not in staging", model.ErrNotFound, r.Fingerprint)
		} else if err != nil {
			return err
		}
		if r.Name != "" {
			name = r.Name
		} else if name == "" {
			name = fp
		}
		if published {
			p.Repeated = true
			p.Messages, err = repeated(ctx, tx, staging, name, r)
			return err
		}

		for _, t := range r.Targets {
			channel, err := findChannel(ctx, tx, t.Channel)
			if err != nil {
				return err
			}
			publisher, err := choosePublisher(ctx, tx, account, channel, t)
			if err != nil {
				return err
			}
			id := catalogue.NewID(r.At)
			res, err := tx.ExecContext(ctx,
				`INSERT INTO messages (id, channel_id, publisher_id, account_id, staging_id, fingerprint, name, description, uploaded, published_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, channel, publisher, account, staging, fp, name, r.Description, uploaded, r.At.UnixMilli())
			if err != nil {
				return err
			}
			seq, err := res.LastInsertId()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO deliveries (subscription_id, message_seq) SELECT id, ? FROM subscriptions WHERE channel_id = ?", seq, channel); err != nil {
				return err
			}
			p.Messages = append(p.Messages, catalogue.Published{Channel: t.Channel, Message: id, Name: name})
		}
		_, err = tx.ExecContext(ctx, "UPDATE staging SET published = 1, updated_at = ?, expires_at = ? WHERE id = ?", r.At.UnixMilli(), r.RememberUntil.UnixMilli(), staging)
		return err
	})
	if err != nil {
		return catalogue.Publication{}, err
	}
	return p, nil
}

// choosePublisher finds which of an account's publisher records to use.
func choosePublisher(ctx context.Context, tx *sql.Tx, account, channel int64, t catalogue.Target) (int64, error) {
	ids, err := collect(ctx, tx, func(rows *sql.Rows) (id int64, err error) { return id, rows.Scan(&id) },
		`SELECT p.id FROM publishers p JOIN publisher_accounts pa ON pa.publisher_id = p.id
		 WHERE pa.account_id = ? AND p.channel_id = ? AND (? = '' OR p.name = ?)`, account, channel, t.Publisher, t.Publisher)
	switch {
	case err != nil:
		return 0, err
	case len(ids) == 0:
		return 0, fmt.Errorf("%w: %s", model.ErrNotPublisher, t.Channel)
	case len(ids) > 1:
		return 0, fmt.Errorf("%w: %s", model.ErrAmbiguousPublisher, t.Channel)
	}
	return ids[0], nil
}

// repeated returns what an earlier request did, if this one is the same.
func repeated(ctx context.Context, tx *sql.Tx, staging int64, name string, r catalogue.PublishRequest) ([]catalogue.Published, error) {
	type done struct {
		catalogue.Published
		publisher, description string
	}
	before, err := collect(ctx, tx, func(rows *sql.Rows) (d done, err error) {
		return d, rows.Scan(&d.Channel.Group, &d.Channel.Channel, &d.Message, &d.Name, &d.publisher, &d.description)
	}, `SELECT g.name, c.name, m.id, m.name, p.name, m.description
	    FROM messages m JOIN channels c ON c.id = m.channel_id JOIN groups g ON g.id = c.group_id JOIN publishers p ON p.id = m.publisher_id
	    WHERE m.staging_id = ?`, staging)
	if err != nil {
		return nil, err
	}
	if len(before) != len(r.Targets) {
		return nil, model.ErrPublishedDifferently
	}
	var out []catalogue.Published
	for _, t := range r.Targets {
		i := slices.IndexFunc(before, func(d done) bool {
			return d.Channel == t.Channel && (t.Publisher == "" || t.Publisher == d.publisher) && d.Name == name && d.description == r.Description
		})
		if i < 0 {
			return nil, model.ErrPublishedDifferently
		}
		out = append(out, before[i].Published)
	}
	return out, nil
}

// findSubscription finds a subscription that an account may collect from.
func findSubscription(ctx context.Context, q querier, by model.AccountRef, s model.SubscriptionRef) (int64, error) {
	account, err := findAccount(ctx, q, by)
	if err != nil {
		return 0, err
	}
	channel, err := findChannel(ctx, q, s.ChannelRef)
	if err != nil {
		return 0, err
	}
	id, err := find(ctx, q, label("subscription "+s.String()), "SELECT id FROM subscriptions WHERE channel_id = ? AND name = ?", channel, s.Subscription)
	if err != nil {
		return 0, err
	}
	var allowed bool
	err = q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM subscription_accounts WHERE subscription_id = ? AND account_id = ?)", id, account).Scan(&allowed)
	if err == nil && !allowed {
		err = fmt.Errorf("%w: %s", model.ErrNotSubscriber, s)
	}
	return id, err
}

func (c *Catalogue) Pending(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, limit int) ([]catalogue.Pending, error) {
	id, err := findSubscription(ctx, c.read, by, s)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, scanPending, selectPending+"WHERE d.subscription_id = ? AND d.state = 'pending' ORDER BY d.message_seq LIMIT ?", id, limit)
}

const selectPending = `
	SELECT m.id, m.fingerprint, m.name, m.description, p.name, m.published_at, coalesce(d.last_fetched, 0), b.key
	FROM deliveries d JOIN messages m ON m.seq = d.message_seq
	JOIN publishers p ON p.id = m.publisher_id JOIN blobs b ON b.fingerprint = m.fingerprint
	`

func scanPending(rows *sql.Rows) (p catalogue.Pending, err error) {
	var fp string
	var published, fetched int64
	if err := rows.Scan(&p.Message, &fp, &p.Name, &p.Description, &p.Publisher, &published, &fetched, &p.Content); err != nil {
		return p, err
	}
	p.Published = time.UnixMilli(published)
	if fetched != 0 {
		p.Fetched = time.UnixMilli(fetched)
	}
	p.Fingerprint, err = model.ParseFingerprint(fp)
	return p, err
}

// findDelivery finds what a subscription was sent.
func findDelivery(ctx context.Context, tx *sql.Tx, subscription int64, message string) (seq int64, state, fp string, err error) {
	err = tx.QueryRowContext(ctx,
		"SELECT m.seq, d.state, m.fingerprint FROM messages m JOIN deliveries d ON d.message_seq = m.seq WHERE m.id = ? AND d.subscription_id = ?", message, subscription).
		Scan(&seq, &state, &fp)
	if errors.Is(err, sql.ErrNoRows) {
		err = fmt.Errorf("%w: message %s", model.ErrNotFound, message)
	}
	return seq, state, fp, err
}

func settled(state string) error { return fmt.Errorf("%w: it was %s", model.ErrSettled, state) }

func (c *Catalogue) Fetch(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, at time.Time) (p catalogue.Pending, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		id, err := findSubscription(ctx, tx, by, s)
		if err != nil {
			return err
		}
		seq, state, _, err := findDelivery(ctx, tx, id, message)
		if err != nil {
			return err
		} else if state != "pending" && state != "acknowledged" {
			return settled(state)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET first_fetched = coalesce(first_fetched, ?1), last_fetched = ?1 WHERE subscription_id = ?2 AND message_seq = ?3", at.UnixMilli(), id, seq); err != nil {
			return err
		}
		found, err := collect(ctx, tx, scanPending, selectPending+"WHERE d.subscription_id = ? AND d.message_seq = ?", id, seq)
		if err != nil {
			return err
		} else if len(found) == 0 {
			return fmt.Errorf("%w: its content is no longer kept", model.ErrSettled)
		}
		p = found[0]
		return nil
	})
	if err != nil {
		return catalogue.Pending{}, err
	}
	return p, nil
}

func (c *Catalogue) Acknowledge(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, fp model.Fingerprint, at time.Time) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findSubscription(ctx, tx, by, s)
		if err != nil {
			return err
		}
		seq, state, actual, err := findDelivery(ctx, tx, id, message)
		switch {
		case err != nil:
			return err
		case actual != fp.String():
			return model.ErrMismatch
		case state == "acknowledged":
			return nil
		case state != "pending":
			return settled(state)
		}
		_, err = tx.ExecContext(ctx, "UPDATE deliveries SET state = 'acknowledged', settled_at = ? WHERE subscription_id = ? AND message_seq = ?", at.UnixMilli(), id, seq)
		return err
	})
}

func (c *Catalogue) ExpireStaging(ctx context.Context, now time.Time) (n int, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM staging WHERE expires_at <= ? AND published = 0", now.UnixMilli()).Scan(&n); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM staging WHERE expires_at <= ?", now.UnixMilli())
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func scanKey(rows *sql.Rows) (k content.Key, err error) { return k, rows.Scan(&k) }

func (c *Catalogue) TakeGarbage(ctx context.Context, limit int) (keys []content.Key, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		keys, err = collect(ctx, tx, scanKey, `
			DELETE FROM blobs WHERE fingerprint IN (
				SELECT fingerprint FROM blobs b
				WHERE NOT EXISTS (SELECT 1 FROM staging WHERE fingerprint = b.fingerprint AND published = 0)
				AND NOT EXISTS (SELECT 1 FROM messages WHERE fingerprint = b.fingerprint AND needs_content = 1)
				LIMIT ?)
			RETURNING key`, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}

func (c *Catalogue) Forgotten(ctx context.Context, keys []content.Key) ([]content.Key, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	list, err := json.Marshal(keys)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, scanKey, "SELECT value FROM json_each(?) WHERE value NOT IN (SELECT key FROM blobs)", string(list))
}

// collect runs a query and gathers its rows.
func collect[T any](ctx context.Context, q querier, scan func(*sql.Rows) (T, error), query string, args ...any) (out []T, err error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}
