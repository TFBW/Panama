package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// subject is what a note is about. At most one of the last two is not 0.
type subject struct{ channel, publisher, subscription int64 }

func orNone(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

func findSubject(ctx context.Context, q querier, s catalogue.Subject) (out subject, err error) {
	if out.channel, err = findChannel(ctx, q, s.Channel); err != nil {
		return out, err
	}
	if s.Publisher != "" {
		out.publisher, err = publisher.find(ctx, q, s.Channel, s.Publisher, model.PublisherRef{ChannelRef: s.Channel, Publisher: s.Publisher}.String())
	} else if s.Subscription != "" {
		out.subscription, err = subscribing.find(ctx, q, s.Channel, s.Subscription, model.SubscriptionRef{ChannelRef: s.Channel, Subscription: s.Subscription}.String())
	}
	return out, err
}

func addNote(ctx context.Context, tx *sql.Tx, s subject, n catalogue.Note) (catalogue.Note, error) {
	res, err := tx.ExecContext(ctx, "INSERT INTO notes (channel_id, publisher_id, subscription_id, written_at, author, text) VALUES (?, ?, ?, ?, ?, ?)",
		s.channel, orNone(s.publisher), orNone(s.subscription), n.At.UnixMilli(), n.Author, n.Text)
	if err != nil {
		return n, err
	}
	id, err := res.LastInsertId()
	n.ID = strconv.FormatInt(id, 10)
	n.At = time.UnixMilli(n.At.UnixMilli())
	return n, err
}

func (c *Catalogue) AddNote(ctx context.Context, about catalogue.Subject, n catalogue.Note) (catalogue.Note, error) {
	if err := n.Check(); err != nil {
		return catalogue.Note{}, err
	}
	err := c.change(ctx, func(tx *sql.Tx) error {
		s, err := findSubject(ctx, tx, about)
		if err != nil {
			return err
		}
		if n, err = addNote(ctx, tx, s, n); err != nil {
			return err
		}
		return record(ctx, tx, catalogue.NoteEvent(about, n))
	})
	if err != nil {
		return catalogue.Note{}, err
	}
	return n, nil
}

func (c *Catalogue) ListNotes(ctx context.Context, about catalogue.Subject, before string, limit int) ([]catalogue.Note, error) {
	s, err := findSubject(ctx, c.read, about)
	if err != nil {
		return nil, err
	}
	first := int64(1) << 62
	if before != "" {
		if first, err = strconv.ParseInt(before, 10, 64); err != nil {
			return nil, fmt.Errorf("%w: note %q", model.ErrNotFound, before)
		}
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (n catalogue.Note, err error) {
		var id int64
		err = rows.Scan(&id, milli{&n.At}, &n.Author, &n.Text)
		n.ID = strconv.FormatInt(id, 10)
		return n, err
	}, `SELECT id, written_at, author, text FROM notes WHERE channel_id = ? AND publisher_id IS ? AND subscription_id IS ? AND id < ? ORDER BY id DESC LIMIT ?`,
		s.channel, orNone(s.publisher), orNone(s.subscription), first, limit)
}

func (c *Catalogue) Silence(ctx context.Context, ref model.SubscriptionRef, until time.Time, why catalogue.Note) error {
	if err := why.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		s, err := findSubject(ctx, tx, catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription})
		if err != nil {
			return err
		}
		if err := subscribing.lasting(ctx, tx, s.subscription, ref.String()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE subscriptions SET silenced_until = ? WHERE id = ?", orNever(until), s.subscription); err != nil {
			return err
		}
		if _, err := addNote(ctx, tx, s, why); err != nil {
			return err
		}
		return record(ctx, tx, catalogue.SilenceEvent(ref, until, why))
	})
}

func (c *Catalogue) Reconfirm(ctx context.Context, by model.AccountRef, ref model.SubscriptionRef, reviewBy time.Time, n catalogue.Note) error {
	if err := n.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findSubscriptionFor(ctx, tx, by, ref, true)
		if err != nil {
			return err
		}
		if err := subscribing.lasting(ctx, tx, id, ref.String()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE subscriptions SET review_by = ?, version = version + 1 WHERE id = ?", orNever(reviewBy), id); err != nil {
			return err
		}
		channel, err := findChannel(ctx, tx, ref.ChannelRef)
		if err != nil {
			return err
		}
		if _, err := addNote(ctx, tx, subject{channel: channel, subscription: id}, n); err != nil {
			return err
		}
		return record(ctx, tx, catalogue.ReconfirmationEvent(ref, n))
	})
}

func (c *Catalogue) Collections(ctx context.Context, ref model.SubscriptionRef, limit int) ([]time.Time, error) {
	s, err := findSubject(ctx, c.read, catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription})
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (t time.Time, err error) { return t, rows.Scan(milli{&t}) },
		"SELECT settled_at FROM deliveries WHERE subscription_id = ? AND state = 'acknowledged' ORDER BY message_seq DESC LIMIT ?", s.subscription, limit)
}

func (c *Catalogue) Seen(ctx context.Context, s catalogue.Sightings) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		for ref, at := range s.Subscriptions {
			if _, err := tx.ExecContext(ctx, `
				UPDATE subscriptions SET seen_at = max(?1, coalesce(seen_at, 0)) WHERE name = ?2 AND channel_id = (
					SELECT c.id FROM channels c JOIN groups g ON g.id = c.group_id WHERE c.name = ?3 AND g.name = ?4)`,
				at.UnixMilli(), ref.Subscription, ref.Channel, ref.Group); err != nil {
				return err
			}
		}
		for ref, at := range s.Accounts {
			if _, err := tx.ExecContext(ctx, "UPDATE accounts SET seen_at = max(?1, coalesce(seen_at, 0)) WHERE name = ?2 AND group_id = (SELECT id FROM groups WHERE name = ?3)",
				at.UnixMilli(), ref.Account, ref.Group); err != nil {
				return err
			}
		}
		for id, at := range s.Credentials {
			if _, err := tx.ExecContext(ctx, "UPDATE credentials SET used_at = max(?1, coalesce(used_at, 0)) WHERE id = ?2", at.UnixMilli(), id); err != nil {
				return err
			}
		}
		return nil
	})
}

func (c *Catalogue) Statistics(ctx context.Context, group string, now time.Time) (out catalogue.Statistics, err error) {
	tx, err := c.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // so that it all agrees
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback() }()
	if group != "" {
		if _, err := findGroup(ctx, tx, group); err != nil {
			return out, err
		}
	}
	const inGroup = "WHERE ?1 IN ('', g.name) ORDER BY g.name, "
	const current = "WHERE ?1 IN ('', g.name) AND x.ended_at IS NULL AND c.stage <> 'archived' ORDER BY g.name, "
	if out.Channels, err = collect(ctx, tx, scanChannel, selectChannel+inGroup+"c.name", group); err != nil {
		return out, err
	}
	ps, err := collect(ctx, tx, publisher.scan, publisher.sel()+current+"c.name, x.name", group)
	if err != nil {
		return out, err
	}
	for _, p := range ps {
		out.Publishers = append(out.Publishers, p.toPublisher())
	}
	ss, err := collect(ctx, tx, subscribing.scan, subscribing.sel()+current+"c.name, x.name", group)
	if err != nil {
		return out, err
	}
	owed, err := backlogs(ctx, tx, `d.subscription_id IN (
		SELECT s.id FROM subscriptions s JOIN channels c ON c.id = s.channel_id JOIN groups g ON g.id = c.group_id WHERE ?1 IN ('', g.name))`, group)
	if err != nil {
		return out, err
	}
	for _, s := range ss {
		s.subscription.Backlog = owed[s.id]
		out.Subscriptions = append(out.Subscriptions, s.toSubscription())
	}
	if out.Staging, err = collect(ctx, tx, func(rows *sql.Rows) (s catalogue.StagingStatistics, err error) {
		return s, rows.Scan(&s.Account.Group, &s.Account.Account, &s.Files, &s.Bytes, milli{&s.Oldest})
	}, `SELECT g.name, a.name, count(*), sum(b.length), min(s.updated_at)
	    FROM staging s JOIN blobs b ON b.fingerprint = s.fingerprint JOIN accounts a ON a.id = s.account_id JOIN groups g ON g.id = a.group_id
	    WHERE s.published = 0 AND ?1 IN ('', g.name) GROUP BY a.id ORDER BY g.name, a.name`, group); err != nil {
		return out, err
	}
	if out.Certificates, err = collect(ctx, tx, func(rows *sql.Rows) (e catalogue.CertificateExpiry, err error) {
		return e, rows.Scan(&e.Account.Group, &e.Account.Account, milli{&e.Expires})
	}, `SELECT g.name, a.name, max(k.expires_at) FROM credentials k JOIN accounts a ON a.id = k.account_id JOIN groups g ON g.id = a.group_id
	    WHERE k.expires_at IS NOT NULL AND ?1 IN ('', g.name) GROUP BY a.id ORDER BY g.name, a.name`, group); err != nil {
		return out, err
	}
	if err := tx.QueryRowContext(ctx, "SELECT coalesce(sum(length), 0), count(damaged_at) FROM blobs").Scan(&out.HeldBytes, &out.Damaged); err != nil || group != "" {
		return out, err
	}
	if out.Reclaimable, err = reclaimable(ctx, tx, now, unmissed); err != nil {
		return out, err
	}
	out.ReclaimableAtLoss, err = reclaimable(ctx, tx, now, unguarded)
	out.ReclaimableAtLoss -= out.Reclaimable
	return out, err
}
