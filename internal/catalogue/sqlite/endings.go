package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

// allows fails unless a channel's stage still allows something.
func allows(ctx context.Context, q querier, ref model.ChannelRef, channel int64, what func(catalogue.Stage) bool) error {
	var stage catalogue.Stage
	var notice string
	if err := q.QueryRowContext(ctx, "SELECT stage, notice FROM channels WHERE id = ?", channel).Scan(&stage, &notice); err != nil {
		return err
	} else if !what(stage) {
		return stage.Refusal(ref, notice)
	}
	return nil
}

// lasting fails if a relation has ended.
func (k kind) lasting(ctx context.Context, q querier, id int64, what string) error {
	var ended bool
	if err := q.QueryRowContext(ctx, fmt.Sprintf("SELECT ended_at IS NOT NULL FROM %ss WHERE id = ?", k), id).Scan(&ended); err != nil {
		return err
	} else if ended {
		return fmt.Errorf("%w: %s %s", model.ErrEnded, k, what)
	}
	return nil
}

// cancel settles the deliveries that meet a condition, called d, and have not
// been.
func cancel(ctx context.Context, tx *sql.Tx, at time.Time, which string, args ...any) error {
	if _, err := tx.ExecContext(ctx, `
		UPDATE work SET ended_at = ?, outcome = 'cancelled' WHERE ended_at IS NULL AND EXISTS (
			SELECT 1 FROM deliveries d WHERE d.subscription_id = work.subscription_id AND d.message_seq = work.message_seq AND d.settled_at IS NULL AND `+which+")",
		append([]any{at.UnixMilli()}, args...)...); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, "UPDATE deliveries AS d SET state = 'cancelled', settled_at = ? WHERE d.settled_at IS NULL AND "+which, append([]any{at.UnixMilli()}, args...)...)
	return err
}

// end ends a relation.
func (k kind) end(ctx context.Context, tx *sql.Tx, id int64, about subject, s catalogue.Subject, what string, why catalogue.Note) error {
	if err := k.lasting(ctx, tx, id, what); err != nil {
		return err
	}
	n, err := catalogue.EndingNote(why)
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("UPDATE %ss SET ended_at = ?, version = version + 1 WHERE id = ?", k), why.At.UnixMilli(), id); err != nil {
		return err
	}
	if _, err := addNote(ctx, tx, about, n); err != nil {
		return err
	}
	return record(ctx, tx, catalogue.EndingEvent(s, why))
}

func (c *Catalogue) EndPublisher(ctx context.Context, p model.PublisherRef, why catalogue.Note) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		about := catalogue.Subject{Channel: p.ChannelRef, Publisher: p.Publisher}
		s, err := findSubject(ctx, tx, about)
		if err != nil {
			return err
		}
		return publisher.end(ctx, tx, s.publisher, s, about, p.String(), why)
	})
}

func (c *Catalogue) EndSubscription(ctx context.Context, by model.AccountRef, ref model.SubscriptionRef, why catalogue.Note) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		if _, err := findSubscriptionFor(ctx, tx, by, ref, true); err != nil {
			return err
		}
		about := catalogue.Subject{Channel: ref.ChannelRef, Subscription: ref.Subscription}
		s, err := findSubject(ctx, tx, about)
		if err != nil {
			return err
		}
		if err := subscribing.end(ctx, tx, s.subscription, s, about, ref.String(), why); err != nil {
			return err
		}
		return cancel(ctx, tx, why.At, "d.subscription_id = ?", s.subscription)
	})
}

func (c *Catalogue) Withdraw(ctx context.Context, by model.AccountRef, ch model.ChannelRef, message string, why catalogue.Note) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, by)
		if err != nil {
			return err
		}
		channel, err := findChannel(ctx, tx, ch)
		if err != nil {
			return err
		}
		var seq int64
		var name string
		var withdrawn, allowed bool
		err = tx.QueryRowContext(ctx, `
			SELECT seq, name, withdrawn_at IS NOT NULL,
				EXISTS (SELECT 1 FROM publisher_accounts x JOIN publishers p ON p.id = x.publisher_id
				        WHERE x.publisher_id = messages.publisher_id AND x.account_id = ?1 AND p.ended_at IS NULL)
			FROM messages WHERE id = ?2 AND channel_id = ?3`, account, message, channel).Scan(&seq, &name, &withdrawn, &allowed)
		if err == nil && !allowed {
			allowed, err = manages(ctx, tx, account, ch.Group)
		}
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return fmt.Errorf("%w: message %s", model.ErrNotFound, message)
		case err != nil:
			return err
		case !allowed:
			return fmt.Errorf("%w: only the publisher of a message can withdraw it, or whoever manages the channel", model.ErrNotPublisher)
		case withdrawn:
			return fmt.Errorf("%w: message %s was withdrawn", model.ErrEnded, message)
		}
		n, err := catalogue.WithdrawalNote(message, name, why)
		if err != nil {
			return err
		}
		if _, err := addNote(ctx, tx, subject{channel: channel}, n); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE messages SET needs_content = 0, withdrawn_at = ?, withdrawn_by = ?, withdrawn_why = ? WHERE seq = ?",
			why.At.UnixMilli(), why.Author, why.Text, seq); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE channels SET withdrawals = withdrawals + 1 WHERE id = ?", channel); err != nil {
			return err
		}
		if err := record(ctx, tx, catalogue.WithdrawalEvent(ch, message, name, why)); err != nil {
			return err
		}
		return cancel(ctx, tx, why.At, "d.message_seq = ?", seq)
	})
}

type numbered struct {
	seq int64
	catalogue.Message
}

func scanMessage(rows *sql.Rows) (m numbered, err error) {
	var fp string
	if err := rows.Scan(&m.seq, &m.ID, &fp, &m.Name, &m.Description, &m.Publisher, &m.By.Group, &m.By.Account, milli{&m.Published}, &m.Uploaded, &m.Kept, &m.Damaged, &m.Content,
		milli{&m.Withdrawal.At}, &m.Withdrawal.By, &m.Withdrawal.Reason); err != nil {
		return m, err
	}
	m.Fingerprint, err = model.ParseFingerprint(fp)
	return m, err
}

func (c *Catalogue) messages(ctx context.Context, where string, args ...any) ([]catalogue.Message, error) {
	tx, err := c.read.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}) // so that they agree with their deliveries
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	found, err := collect(ctx, tx, scanMessage, `
		SELECT m.seq, m.id, m.fingerprint, m.name, m.description, p.name, ag.name, a.name, m.published_at, m.uploaded, m.needs_content,
			m.needs_content AND EXISTS (SELECT 1 FROM blobs WHERE fingerprint = m.fingerprint AND damaged_at IS NOT NULL),
			CASE WHEN m.needs_content THEN (SELECT key FROM blobs WHERE fingerprint = m.fingerprint) ELSE '' END,
			m.withdrawn_at, coalesce(m.withdrawn_by, ''), coalesce(m.withdrawn_why, '')
		FROM messages m JOIN publishers p ON p.id = m.publisher_id JOIN accounts a ON a.id = m.account_id JOIN groups ag ON ag.id = a.group_id `+where, args...)
	if err != nil {
		return nil, err
	}
	var out []catalogue.Message
	for _, m := range found {
		m.Deliveries, err = collect(ctx, tx, func(rows *sql.Rows) (d catalogue.Delivery, err error) {
			return d, rows.Scan(&d.Subscription, &d.State, milli{&d.First}, milli{&d.Last}, milli{&d.Settled})
		}, `SELECT s.name, d.state, d.first_fetched, d.last_fetched, d.settled_at
		    FROM deliveries d JOIN subscriptions s ON s.id = d.subscription_id WHERE d.message_seq = ? ORDER BY s.name`, m.seq)
		if err != nil {
			return nil, err
		}
		out = append(out, m.Message)
	}
	return out, nil
}

func (c *Catalogue) ListMessages(ctx context.Context, ch model.ChannelRef, before string, limit int) ([]catalogue.Message, error) {
	channel, err := findChannel(ctx, c.read, ch)
	if err != nil {
		return nil, err
	}
	first := int64(1) << 62
	if before != "" {
		if first, err = find(ctx, c.read, label("message "+before), "SELECT seq FROM messages WHERE id = ? AND channel_id = ?", before, channel); err != nil {
			return nil, err
		}
	}
	return c.messages(ctx, "WHERE m.channel_id = ? AND m.seq < ? ORDER BY m.seq DESC LIMIT ?", channel, first, limit)
}

func (c *Catalogue) GetMessage(ctx context.Context, ch model.ChannelRef, id string) (catalogue.Message, error) {
	channel, err := findChannel(ctx, c.read, ch)
	if err != nil {
		return catalogue.Message{}, err
	}
	ms, err := c.messages(ctx, "WHERE m.id = ? AND m.channel_id = ?", id, channel)
	if err != nil {
		return catalogue.Message{}, err
	} else if len(ms) == 0 {
		return catalogue.Message{}, fmt.Errorf("%w: message %s", model.ErrNotFound, id)
	}
	return ms[0], nil
}

func (c *Catalogue) Involved(ctx context.Context, a model.AccountRef, ch model.ChannelRef) (ok bool, err error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return false, err
	}
	channel, err := findChannel(ctx, c.read, ch)
	if err != nil {
		return false, err
	}
	err = c.read.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM publisher_accounts x JOIN publishers p ON p.id = x.publisher_id WHERE x.account_id = ?1 AND p.channel_id = ?2 AND p.ended_at IS NULL)
		OR EXISTS (SELECT 1 FROM subscription_accounts x JOIN subscriptions s ON s.id = x.subscription_id WHERE x.account_id = ?1 AND s.channel_id = ?2 AND s.ended_at IS NULL)`,
		account, channel).Scan(&ok)
	return ok, err
}

func (c *Catalogue) Prune(ctx context.Context, before time.Time, limit int) (n int, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		old, err := collect(ctx, tx, func(rows *sql.Rows) (seq int64, err error) { return seq, rows.Scan(&seq) },
			"SELECT seq FROM messages WHERE published_at < ? AND needs_content = 0 ORDER BY published_at LIMIT ?", before.UnixMilli(), limit)
		if err != nil {
			return err
		}
		n = len(old)
		for _, seq := range old {
			for _, q := range []string{
				"DELETE FROM work WHERE (subscription_id, message_seq) IN (SELECT subscription_id, message_seq FROM deliveries WHERE message_seq = ?)",
				"DELETE FROM deliveries WHERE message_seq = ?",
				"DELETE FROM messages WHERE seq = ?",
			} {
				if _, err := tx.ExecContext(ctx, q, seq); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// sound fails if content is damaged.
func sound(ctx context.Context, q querier, fingerprint string) error {
	var damaged bool
	if err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM blobs WHERE fingerprint = ? AND damaged_at IS NOT NULL)", fingerprint).Scan(&damaged); err != nil {
		return err
	} else if damaged {
		return model.ErrDamaged
	}
	return nil
}

func (c *Catalogue) LeastChecked(ctx context.Context) (k content.Key, at time.Time, ok bool, err error) {
	err = c.read.QueryRowContext(ctx, "SELECT key, checked_at FROM blobs ORDER BY checked_at LIMIT 1").Scan(&k, milli{&at})
	if errors.Is(err, sql.ErrNoRows) {
		return "", time.Time{}, false, nil
	}
	return k, at, err == nil, err
}

func (c *Catalogue) Checked(ctx context.Context, key content.Key, at time.Time, sound bool) (news bool, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		err := tx.QueryRowContext(ctx, "SELECT (damaged_at IS NULL) <> ? FROM blobs WHERE key = ?", sound, key).Scan(&news)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		} else if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE blobs SET checked_at = ?1, damaged_at = CASE WHEN ?2 THEN NULL ELSE coalesce(damaged_at, ?1) END WHERE key = ?3", at.UnixMilli(), sound, key)
		return err
	})
	return news && err == nil, err
}
