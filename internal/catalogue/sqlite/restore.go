package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// Dump writes a copy of the whole database to a new file, as it is at one moment.
// The server can go on running.
func (c *Catalogue) Dump(ctx context.Context, path string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) // SQLite would let others read it
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	_, err = c.write.ExecContext(ctx, "VACUUM INTO ?", path)
	return err
}

// Verify looks for damage to the database itself.
func (c *Catalogue) Verify(ctx context.Context) error {
	found, err := collect(ctx, c.read, func(rows *sql.Rows) (s string, err error) { return s, rows.Scan(&s) }, "PRAGMA integrity_check(5)")
	if err != nil {
		return err
	} else if !slices.Equal(found, []string{"ok"}) {
		return fmt.Errorf("the database is damaged: %v", found)
	}
	return nil
}

var errDry = errors.New("only a rehearsal")

func (c *Catalogue) RestoreChannel(ctx context.Context, d catalogue.ChannelDump, as model.ChannelRef, by catalogue.Created, dry bool) (out catalogue.Restored, err error) {
	r, err := d.Records(as)
	if err != nil {
		return out, err
	}
	out = catalogue.Restored{Channel: as, Messages: len(r.Messages)}
	err = c.change(ctx, func(tx *sql.Tx) error {
		if err := restore(ctx, tx, d, r, by, &out); err != nil {
			return err
		}
		if dry {
			return errDry
		}
		return nil
	})
	if errors.Is(err, errDry) {
		return out, nil
	} else if err != nil {
		return catalogue.Restored{}, err
	}
	return out, nil
}

func restore(ctx context.Context, tx *sql.Tx, d catalogue.ChannelDump, r catalogue.Records, by catalogue.Created, out *catalogue.Restored) error {
	exec := func(query string, args ...any) error { _, err := tx.ExecContext(ctx, query, args...); return err }
	for _, g := range r.Groups {
		if _, err := findGroup(ctx, tx, g.Name); err == nil {
			continue
		} else if !errors.Is(err, model.ErrNotFound) {
			return err
		}
		if err := createGroup(ctx, tx, g); err != nil {
			return err
		}
		g.Created = by // as far as this server is concerned
		if err := record(ctx, tx, g.Creation()); err != nil {
			return err
		}
		out.Groups = append(out.Groups, g.Name)
	}
	for _, a := range r.Accounts {
		if _, err := findAccount(ctx, tx, a.AccountRef); err == nil {
			out.Existing = append(out.Existing, a.AccountRef)
			continue
		} else if !errors.Is(err, model.ErrNotFound) {
			return err
		}
		if err := createAccount(ctx, tx, a); err != nil {
			return err
		}
		a.Created = by
		if err := record(ctx, tx, a.Creation()); err != nil {
			return err
		}
		out.Accounts = append(out.Accounts, a.AccountRef)
	}
	for _, k := range r.Credentials {
		if slices.Contains(out.Accounts, k.Account) {
			if err := createCredential(ctx, tx, k); err != nil {
				return err
			}
			k.Created = by
			if err := record(ctx, tx, k.Creation()); err != nil {
				return err
			}
		}
	}
	if err := createChannel(ctx, tx, r.Channel); err != nil {
		return err
	}
	channel, err := findChannel(ctx, tx, r.Channel.ChannelRef)
	if err != nil {
		return err
	}
	if err := exec("UPDATE channels SET withdrawals = ?, published = ? WHERE id = ?", r.Channel.Withdrawals, r.Channel.Published, channel); err != nil {
		return err
	}
	publishers, subscriptions := map[string]int64{}, map[string]int64{}
	for _, p := range r.Publishers {
		id, err := publisher.insert(ctx, tx, channel, p.String(), fromPublisher(p))
		if err != nil {
			return err
		}
		publishers[p.Publisher] = id
		if err := exec("UPDATE publishers SET last_published_at = ?, messages = ?, bytes = ?, ended_at = ? WHERE id = ?", orNever(p.LastPublished), p.Messages, p.Bytes, orNever(p.Ended), id); err != nil {
			return err
		}
	}
	for _, s := range r.Subscriptions {
		id, err := subscribing.insert(ctx, tx, channel, s.String(), fromSubscription(s))
		if err != nil {
			return err
		}
		subscriptions[s.Subscription] = id
		a := s.Activity
		if err := exec(`UPDATE subscriptions SET silenced_until = ?, seen_at = ?, fetched_at = ?, acknowledged_at = ?, missed_at = ?, acknowledgements = ?, misses = ?, ended_at = ? WHERE id = ?`,
			orNever(s.SilencedUntil), orNever(a.Seen), orNever(a.Fetched), orNever(a.Acknowledged), orNever(a.Missed), a.Acknowledgements, a.Misses, orNever(s.Ended), id); err != nil {
			return err
		}
	}
	for _, n := range r.Notes {
		if _, err := addNote(ctx, tx, subject{channel, publishers[n.About.Publisher], subscriptions[n.About.Subscription]}, n.Note); err != nil {
			return err
		}
	}
	missing := map[model.Fingerprint]bool{}
	for _, m := range r.Messages {
		account, err := findAccount(ctx, tx, m.Account)
		if err != nil {
			return err
		}
		fp := m.Fingerprint.String()
		w := m.Withdrawal
		seq, err := insert(ctx, tx, "message "+m.ID, `
			INSERT INTO messages (id, channel_id, publisher_id, account_id, fingerprint, length, name, description, uploaded, published_at, needs_content, withdrawn_at, withdrawn_by, withdrawn_why)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			m.ID, channel, publishers[m.Publisher], account, fp, m.Fingerprint.Length, m.Name, m.Description, m.Uploaded, m.Published.UnixMilli(), m.Owed, orNever(w.At), orNull(w.By), orNull(w.Reason))
		if err != nil {
			return err
		}
		for _, x := range m.Deliveries {
			if err := exec("INSERT INTO deliveries (subscription_id, message_seq, state, first_fetched, last_fetched, settled_at) VALUES (?, ?, ?, ?, ?, ?)",
				subscriptions[x.Subscription], seq, string(x.State), orNever(x.First), orNever(x.Last), orNever(x.Settled)); err != nil {
				return err
			}
		}
		if !m.Owed {
			continue
		}
		out.Owed++
		var held, damaged bool
		if err := tx.QueryRowContext(ctx, "SELECT count(*) > 0, count(damaged_at) > 0 FROM blobs WHERE fingerprint = ?", fp).Scan(&held, &damaged); err != nil {
			return err
		}
		k := content.NewKey(m.Fingerprint)
		if !held {
			if err := exec("INSERT INTO blobs (fingerprint, key, length, checked_at, damaged_at) VALUES (?, ?, ?, ?4, ?4)", fp, k, m.Fingerprint.Length, by.At.UnixMilli()); err != nil {
				return err
			}
		}
		if (!held || damaged) && !missing[m.Fingerprint] {
			missing[m.Fingerprint] = true
			out.Missing = append(out.Missing, k)
		}
	}
	if _, err := addNote(ctx, tx, subject{channel: channel}, catalogue.RestorationNote(d, by)); err != nil {
		return err
	}
	return record(ctx, tx, catalogue.RestorationEvent(*out, d, by))
}

func (c *Catalogue) Supply(ctx context.Context, key content.Key, at time.Time) (old content.Key, err error) {
	fp, err := key.Fingerprint()
	if err != nil {
		return "", err
	}
	err = c.change(ctx, func(tx *sql.Tx) error {
		var damaged bool
		err := tx.QueryRowContext(ctx, "SELECT key, damaged_at IS NOT NULL FROM blobs WHERE fingerprint = ?", fp.String()).Scan(&old, &damaged)
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: nothing needs %s", model.ErrNotFound, fp)
		} else if err != nil {
			return err
		} else if !damaged {
			return fmt.Errorf("%w: %s, and there is nothing wrong with it", model.ErrExists, fp)
		}
		_, err = tx.ExecContext(ctx, "UPDATE blobs SET key = ?, checked_at = ?, damaged_at = NULL WHERE fingerprint = ?", key, at.UnixMilli(), fp.String())
		return err
	})
	if err != nil {
		return "", err
	}
	return old, nil
}

func (c *Catalogue) Reconcile(ctx context.Context, present []content.Key, now time.Time) (sound, damaged int, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "CREATE TEMP TABLE present (key TEXT PRIMARY KEY) WITHOUT ROWID"); err != nil {
			return err
		}
		for _, k := range present {
			if _, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO temp.present VALUES (?)", k); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE blobs SET checked_at = 0, damaged_at = CASE WHEN key IN (SELECT key FROM temp.present) THEN NULL ELSE ? END", now.UnixMilli()); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) - count(damaged_at), count(damaged_at) FROM blobs").Scan(&sound, &damaged); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "DROP TABLE temp.present")
		return err
	})
	return sound, damaged, err
}

func (c *Catalogue) RecheckDamaged(ctx context.Context) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE blobs SET checked_at = 0 WHERE damaged_at IS NOT NULL")
		return err
	})
}
