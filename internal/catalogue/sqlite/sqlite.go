// Package sqlite keeps the catalogue in an SQLite database.
package sqlite

import (
	"cmp"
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
		if version == 0 {
			version = baseline - 1 // a new database
		} else if version < baseline {
			return errors.New("the database was made by an early prototype of Panama, and cannot be brought up to date; start again with a new directory")
		}
		latest := baseline - 1 + len(migrations)
		if version > latest {
			return fmt.Errorf("the database is from a newer version of Panama (schema %d; this version knows %d)", version, latest)
		}
		for ; version < latest; version++ {
			if _, err := tx.ExecContext(ctx, migrations[version-baseline+1]); err != nil {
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
		fp := r.Fingerprint.String()
		surplus = ""
		var damaged bool
		err = tx.QueryRowContext(ctx, "SELECT key, damaged_at IS NOT NULL FROM blobs WHERE fingerprint = ?", fp).Scan(&surplus, &damaged)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, "INSERT INTO blobs (fingerprint, key, length, checked_at) VALUES (?, ?, ?, ?)", fp, key, r.Fingerprint.Length, r.At.UnixMilli())
		case err == nil && damaged: // so this copy takes its place
			_, err = tx.ExecContext(ctx, "UPDATE blobs SET key = ?, checked_at = ?, damaged_at = NULL WHERE fingerprint = ?", key, r.At.UnixMilli(), fp)
		case err == nil:
			surplus = key
		}
		if err != nil {
			return err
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
			EXISTS (SELECT 1 FROM blobs WHERE fingerprint = ?1 AND damaged_at IS NULL),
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
		var staged string // its name there
		var uploaded, published bool
		err = tx.QueryRowContext(ctx, "SELECT id, name, uploaded, published FROM staging WHERE account_id = ? AND fingerprint = ?", account, fp).
			Scan(&staging, &staged, &uploaded, &published)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: %s is not in staging", model.ErrNotFound, r.Fingerprint)
		} else if err != nil {
			return err
		}
		name := cmp.Or(r.Name, staged, fp)
		if published {
			p.Repeated = true
			// The names that it has in the channels can be different.
			if name != staged {
				return model.ErrPublishedDifferently
			}
			p.Messages, err = repeated(ctx, tx, staging, r)
			return err
		}

		if err := sound(ctx, tx, fp); err != nil {
			return err
		}
		for _, t := range r.Targets {
			to, err := destination(ctx, tx, account, t)
			if err != nil {
				return err
			}
			if err := to.record.Admits(r.Fingerprint.Length); err != nil {
				return err
			}
			final, err := to.name(ctx, tx, name, r.At)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE channels SET published = published + 1 WHERE id = ?", to.channel); err != nil {
				return err
			}
			id := catalogue.NewID(r.At)
			res, err := tx.ExecContext(ctx,
				`INSERT INTO messages (id, channel_id, publisher_id, account_id, staging_id, fingerprint, length, name, description, uploaded, published_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				id, to.channel, to.publisher, account, staging, fp, r.Fingerprint.Length, final, r.Description, uploaded, r.At.UnixMilli())
			if err != nil {
				return err
			}
			seq, err := res.LastInsertId()
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO deliveries (subscription_id, message_seq) SELECT id, ? FROM subscriptions WHERE channel_id = ? AND ended_at IS NULL AND courtesy = 0", seq, to.channel); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE publishers SET last_published_at = max(?, coalesce(last_published_at, 0)), messages = messages + 1, bytes = bytes + ? WHERE id = ?",
				r.At.UnixMilli(), r.Fingerprint.Length, to.publisher); err != nil {
				return err
			}
			m := catalogue.Published{Channel: t.Channel, Message: id, Name: final}
			p.Messages = append(p.Messages, m)
			if err := record(ctx, tx, catalogue.PublicationEvent(m, r.Account, to.as, r.Fingerprint.Length, r.At)); err != nil {
				return err
			}
		}
		_, err = tx.ExecContext(ctx, "UPDATE staging SET published = 1, name = ?, updated_at = ?, expires_at = ? WHERE id = ?", name, r.At.UnixMilli(), r.RememberUntil.UnixMilli(), staging)
		return err
	})
	if err != nil {
		return catalogue.Publication{}, err
	}
	return p, nil
}

// A place is where something is to be published.
type place struct {
	channel, publisher int64
	record             catalogue.Channel
	as                 string // the publisher's name
}

// destination finds a channel that an account may publish to now.
func destination(ctx context.Context, tx querier, account int64, t catalogue.Target) (p place, err error) {
	if p.channel, err = findChannel(ctx, tx, t.Channel); err != nil {
		return p, err
	}
	if p.record, err = one(ctx, tx, "channel "+t.Channel.String(), scanChannel, selectChannel+"WHERE c.id = ?", p.channel); err != nil {
		return p, err
	}
	if !p.record.Stage.Publishing() {
		return p, p.record.Stage.Refusal(t.Channel, p.record.Notice)
	}
	if p.publisher, err = choosePublisher(ctx, tx, account, p.channel, t); err != nil {
		return p, err
	}
	return p, tx.QueryRowContext(ctx, "SELECT name FROM publishers WHERE id = ?", p.publisher).Scan(&p.as)
}

// name returns the name that the next file there would have.
func (p place) name(ctx context.Context, q querier, supplied string, at time.Time) (string, error) {
	name, err := p.record.Naming.Apply(p.record.ChannelRef, catalogue.Supplied{Name: supplied, Publisher: p.as, At: at, Number: p.record.Published + 1})
	if err != nil || !p.record.Naming.Unique {
		return name, err
	}
	var taken bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM messages WHERE channel_id = ? AND name = ? AND withdrawn_at IS NULL)", p.channel, name).Scan(&taken); err != nil {
		return "", err
	} else if taken {
		return "", catalogue.Taken(p.record.ChannelRef, name)
	}
	return name, nil
}

func (c *Catalogue) Preview(ctx context.Context, by model.AccountRef, to catalogue.Target, name string, at time.Time) (string, error) {
	if err := cmp.Or(to.Check(), model.CheckName(name)); err != nil {
		return "", err
	}
	account, err := findAccount(ctx, c.read, by)
	if err != nil {
		return "", err
	}
	p, err := destination(ctx, c.read, account, to)
	if err != nil {
		return "", err
	}
	return p.name(ctx, c.read, name, at)
}

// choosePublisher finds which of an account's publisher records to use.
func choosePublisher(ctx context.Context, tx querier, account, channel int64, t catalogue.Target) (int64, error) {
	ended := 0
	ids, err := collect(ctx, tx, func(rows *sql.Rows) (id int64, err error) {
		var e bool
		err = rows.Scan(&id, &e)
		if e {
			ended++
		}
		return id, err
	}, `SELECT p.id, p.ended_at IS NOT NULL FROM publishers p JOIN publisher_accounts pa ON pa.publisher_id = p.id
	    WHERE pa.account_id = ? AND p.channel_id = ? AND (? = '' OR p.name = ?) ORDER BY p.ended_at IS NOT NULL`, account, channel, t.Publisher, t.Publisher)
	if err != nil {
		return 0, err
	}
	ids = ids[:len(ids)-ended] // which come last
	switch {
	case len(ids) == 0 && ended > 0:
		return 0, fmt.Errorf("%w: you are no longer a publisher on %s", model.ErrClosed, t.Channel)
	case len(ids) == 0:
		return 0, fmt.Errorf("%w: %s", model.ErrNotPublisher, t.Channel)
	case len(ids) > 1:
		return 0, fmt.Errorf("%w: %s", model.ErrAmbiguousPublisher, t.Channel)
	}
	return ids[0], nil
}

// repeated returns what an earlier request did, if this one is the same.
func repeated(ctx context.Context, tx *sql.Tx, staging int64, r catalogue.PublishRequest) ([]catalogue.Published, error) {
	type done struct {
		catalogue.Published
		publisher, description string
		withdrawn              bool
	}
	before, err := collect(ctx, tx, func(rows *sql.Rows) (d done, err error) {
		return d, rows.Scan(&d.Channel.Group, &d.Channel.Channel, &d.Message, &d.Name, &d.publisher, &d.description, &d.withdrawn)
	}, `SELECT g.name, c.name, m.id, m.name, p.name, m.description, m.withdrawn_at IS NOT NULL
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
			return d.Channel == t.Channel && (t.Publisher == "" || t.Publisher == d.publisher) && d.description == r.Description
		})
		if i < 0 {
			return nil, model.ErrPublishedDifferently
		} else if before[i].withdrawn {
			return nil, fmt.Errorf("%w (message %s was withdrawn)", model.ErrPublishedDifferently, before[i].Message)
		}
		out = append(out, before[i].Published)
	}
	return out, nil
}

// findSubscription finds a subscription that an account may collect from.
func findSubscription(ctx context.Context, q querier, by model.AccountRef, s model.SubscriptionRef) (int64, error) {
	return findOpen(ctx, q, by, s, false)
}

// findOpen does the same, and can also let managers in.
func findOpen(ctx context.Context, q querier, by model.AccountRef, s model.SubscriptionRef, managers bool) (int64, error) {
	id, err := findSubscriptionFor(ctx, q, by, s, managers)
	if err != nil {
		return 0, err
	}
	var ended bool
	var stage catalogue.Stage
	var notice string
	if err := q.QueryRowContext(ctx, "SELECT s.ended_at IS NOT NULL, c.stage, c.notice FROM subscriptions s JOIN channels c ON c.id = s.channel_id WHERE s.id = ?", id).Scan(&ended, &stage, &notice); err != nil {
		return 0, err
	} else if ended {
		return 0, fmt.Errorf("%w: subscription %s has ended", model.ErrClosed, s)
	} else if !stage.Collecting() {
		return 0, stage.Refusal(s.ChannelRef, notice)
	}
	return id, nil
}

// findSubscriptionFor is findOpen, except that it does not mind if the
// subscription has ended or its channel is archived.
func findSubscriptionFor(ctx context.Context, q querier, by model.AccountRef, s model.SubscriptionRef, managers bool) (int64, error) {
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
	if err == nil && !allowed && managers {
		allowed, err = manages(ctx, q, account, s.Group)
	}
	if err == nil && !allowed {
		err = fmt.Errorf("%w: %s", model.ErrNotSubscriber, s)
	}
	return id, err
}

func (c *Catalogue) Pending(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, after string, limit int) ([]catalogue.Pending, error) {
	id, err := findSubscription(ctx, c.read, by, s)
	if err != nil {
		return nil, err
	}
	var start int64
	if after != "" {
		if start, err = find(ctx, c.read, label("message "+after), "SELECT m.seq FROM messages m JOIN subscriptions s ON s.channel_id = m.channel_id WHERE m.id = ? AND s.id = ?", after, id); err != nil {
			return nil, err
		}
	}
	if courtesy, err := isCourtesy(ctx, c.read, id); err != nil {
		return nil, err
	} else if courtesy {
		return collect(ctx, c.read, scanPending, selectVisible+"AND m.needs_content = 1 AND m.seq > ? ORDER BY m.seq LIMIT ?", id, start, limit)
	}
	return collect(ctx, c.read, scanPending, selectPending+"WHERE d.subscription_id = ? AND d.state = 'pending' AND d.message_seq > ? ORDER BY d.message_seq LIMIT ?", id, start, limit)
}

func isCourtesy(ctx context.Context, q querier, subscription int64) (courtesy bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT courtesy FROM subscriptions WHERE id = ?", subscription).Scan(&courtesy)
	return courtesy, err
}

// selectVisible is for the messages that a courtesy subscription can see, or could
// if they still had content.
const selectVisible = `
	SELECT m.id, m.fingerprint, m.name, m.description, p.name, m.published_at, 0, coalesce(b.key, '')
	FROM subscriptions s JOIN messages m ON m.channel_id = s.channel_id
	JOIN publishers p ON p.id = m.publisher_id LEFT JOIN blobs b ON b.fingerprint = m.fingerprint
	WHERE s.id = ? AND (s.backlog = 1 OR m.published_at >= s.created_at) `

const pendingColumns = "m.id, m.fingerprint, m.name, m.description, p.name, m.published_at, coalesce(d.last_fetched, 0), b.key"

const selectPending = "SELECT " + pendingColumns + `
	FROM deliveries d JOIN messages m ON m.seq = d.message_seq
	JOIN publishers p ON p.id = m.publisher_id JOIN blobs b ON b.fingerprint = m.fingerprint
	`

func scanPending(rows *sql.Rows) (catalogue.Pending, error) { return scanPendingAfter(rows) }

// scanPendingAfter reads the pendingColumns, and whatever comes before them.
func scanPendingAfter(rows *sql.Rows, before ...any) (p catalogue.Pending, err error) {
	var fp string
	var published, fetched int64
	if err := rows.Scan(append(before, &p.Message, &fp, &p.Name, &p.Description, &p.Publisher, &published, &fetched, &p.Content)...); err != nil {
		return p, err
	}
	p.Published = time.UnixMilli(published)
	if fetched != 0 {
		p.Fetched = time.UnixMilli(fetched)
	}
	p.Fingerprint, err = model.ParseFingerprint(fp)
	return p, err
}

// findCollectable is findDelivery for a subscription that is not a queue.
func findCollectable(ctx context.Context, tx *sql.Tx, subscription int64, message string) (seq int64, state, fp string, err error) {
	queue, err := isQueue(ctx, tx, subscription)
	if err != nil {
		return 0, "", "", err
	}
	seq, state, fp, err = findDelivery(ctx, tx, subscription, message)
	if err == nil && (queue || state == "claimed") {
		err = model.ErrClaimFirst
	}
	return seq, state, fp, err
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

// fetched records that a subscription collected something.
func fetched(ctx context.Context, tx *sql.Tx, subscription int64, at time.Time) error {
	_, err := tx.ExecContext(ctx, "UPDATE subscriptions SET fetched_at = max(?, coalesce(fetched_at, 0)) WHERE id = ?", at.UnixMilli(), subscription)
	return err
}

// acknowledge settles a delivery.
func acknowledge(ctx context.Context, tx *sql.Tx, subscription, message int64, at time.Time) error {
	if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET state = 'acknowledged', settled_at = ? WHERE subscription_id = ? AND message_seq = ?", at.UnixMilli(), subscription, message); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE subscriptions SET acknowledged_at = max(?, coalesce(acknowledged_at, 0)), acknowledgements = acknowledgements + 1 WHERE id = ?", at.UnixMilli(), subscription)
	return err
}

func (c *Catalogue) Fetch(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, at time.Time) (p catalogue.Pending, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		id, err := findSubscription(ctx, tx, by, s)
		if err != nil {
			return err
		}
		if courtesy, err := isCourtesy(ctx, tx, id); err != nil {
			return err
		} else if courtesy {
			p, err = look(ctx, tx, id, message, at)
			return err
		}
		seq, state, fp, err := findCollectable(ctx, tx, id, message)
		if err != nil {
			return err
		} else if state != "pending" && state != "acknowledged" {
			return settled(state)
		}
		if err := kept(ctx, tx, seq); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET first_fetched = coalesce(first_fetched, ?1), last_fetched = ?1 WHERE subscription_id = ?2 AND message_seq = ?3", at.UnixMilli(), id, seq); err != nil {
			return err
		}
		if err := fetched(ctx, tx, id, at); err != nil {
			return err
		}
		if err := sound(ctx, tx, fp); err != nil {
			return err
		}
		p, err = one(ctx, tx, "message "+message, scanPending, selectPending+"WHERE d.subscription_id = ? AND d.message_seq = ?", id, seq)
		return err
	})
	if err != nil {
		return catalogue.Pending{}, err
	}
	return p, nil
}

// look is Fetch for a courtesy subscription.
func look(ctx context.Context, tx *sql.Tx, subscription int64, message string, at time.Time) (p catalogue.Pending, err error) {
	if p, err = one(ctx, tx, "message "+message, scanPending, selectVisible+"AND m.id = ?", subscription, message); err != nil {
		return p, err
	}
	seq, err := find(ctx, tx, label("message "+message), "SELECT seq FROM messages WHERE id = ?", message)
	if err != nil {
		return p, err
	}
	if err := kept(ctx, tx, seq); err != nil {
		return p, err
	}
	if err := sound(ctx, tx, p.Fingerprint.String()); err != nil {
		return p, err
	}
	return p, fetched(ctx, tx, subscription, at)
}

func (c *Catalogue) Acknowledge(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, fp model.Fingerprint, at time.Time) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findSubscription(ctx, tx, by, s)
		if err != nil {
			return err
		}
		if courtesy, err := isCourtesy(ctx, tx, id); err != nil {
			return err
		} else if courtesy {
			return model.ErrCourtesy
		}
		seq, state, actual, err := findCollectable(ctx, tx, id, message)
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
		return acknowledge(ctx, tx, id, seq, at)
	})
}

func scanKey(rows *sql.Rows) (k content.Key, err error) { return k, rows.Scan(&k) }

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
