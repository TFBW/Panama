package sqlite

import (
	"context"
	"database/sql"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/model"
)

func (c *Catalogue) ExpireStaging(ctx context.Context, now time.Time) (map[model.AccountRef]int, error) {
	out := map[model.AccountRef]int{}
	err := c.change(ctx, func(tx *sql.Tx) error {
		_, err := collect(ctx, tx, func(rows *sql.Rows) (_ struct{}, err error) {
			var a model.AccountRef
			var n int
			err = rows.Scan(&a.Group, &a.Account, &n)
			out[a] = n
			return struct{}{}, err
		}, `SELECT g.name, a.name, count(*) FROM staging s JOIN accounts a ON a.id = s.account_id JOIN groups g ON g.id = a.group_id
		    WHERE s.expires_at <= ? AND s.published = 0 GROUP BY a.id`, now.UnixMilli())
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM staging WHERE expires_at <= ?", now.UnixMilli())
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

const dayMilli = 24 * 60 * 60 * 1000

func (c *Catalogue) Expire(ctx context.Context, now time.Time) (map[model.SubscriptionRef]int, error) {
	out := map[model.SubscriptionRef]int{}
	err := c.change(ctx, func(tx *sql.Tx) error {
		// End claims that are too old. Their deliveries are dealt with below,
		// along with the rest.
		if _, err := tx.ExecContext(ctx, `
			UPDATE work SET ended_at = ?1, outcome = 'expired' WHERE ended_at IS NULL AND EXISTS (
				SELECT 1 FROM subscriptions s JOIN channels c ON c.id = s.channel_id
				WHERE s.id = work.subscription_id AND work.claimed_at <= ?1 - c.keep_days * ?2)`, now.UnixMilli(), dayMilli); err != nil {
			return err
		}
		type missed struct {
			subscription, message int64
			ref                   model.SubscriptionRef
		}
		found, err := collect(ctx, tx, func(rows *sql.Rows) (m missed, err error) {
			return m, rows.Scan(&m.subscription, &m.message, &m.ref.Group, &m.ref.Channel, &m.ref.Subscription)
		}, `
			SELECT d.subscription_id, d.message_seq, g.name, c.name, s.name
			FROM subscriptions s JOIN channels c ON c.id = s.channel_id JOIN groups g ON g.id = c.group_id
			JOIN deliveries d ON d.subscription_id = s.id AND d.settled_at IS NULL JOIN messages m ON m.seq = d.message_seq
			WHERE (d.state = 'pending' AND coalesce(d.requeued_at, m.published_at) <= ?1 - c.keep_days * ?2)
			OR (d.state = 'claimed' AND NOT EXISTS (
				SELECT 1 FROM work w WHERE w.subscription_id = d.subscription_id AND w.message_seq = d.message_seq AND w.ended_at IS NULL))`,
			now.UnixMilli(), dayMilli)
		if err != nil {
			return err
		}
		for _, m := range found {
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET state = 'missed', settled_at = ? WHERE subscription_id = ? AND message_seq = ?", now.UnixMilli(), m.subscription, m.message); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE subscriptions SET missed_at = max(?, coalesce(missed_at, 0)), misses = misses + 1 WHERE id = ?", now.UnixMilli(), m.subscription); err != nil {
				return err
			}
			out[m.ref]++
		}
		_, err = tx.ExecContext(ctx, `
			UPDATE messages SET needs_content = 0 WHERE needs_content = 1
			AND NOT EXISTS (SELECT 1 FROM deliveries WHERE message_seq = messages.seq AND settled_at IS NULL)
			AND EXISTS (SELECT 1 FROM channels c WHERE c.id = messages.channel_id AND (
				messages.published_at <= ?1 - c.keep_days * ?2
				OR c.early_release AND EXISTS (SELECT 1 FROM deliveries WHERE message_seq = messages.seq)))`, now.UnixMilli(), dayMilli)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// unneeded is a condition on a row of blobs, called b.
const unneeded = `
	NOT EXISTS (SELECT 1 FROM staging WHERE fingerprint = b.fingerprint AND published = 0)
	AND NOT EXISTS (SELECT 1 FROM messages WHERE fingerprint = b.fingerprint AND needs_content = 1)`

func (c *Catalogue) TakeGarbage(ctx context.Context, now time.Time, keep time.Duration, limit int) (keys []content.Key, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE blobs AS b SET unneeded_since = ? WHERE unneeded_since IS NULL AND "+unneeded, now.UnixMilli()); err != nil {
			return err
		}
		keys, err = collect(ctx, tx, scanKey, `
			DELETE FROM blobs WHERE fingerprint IN (SELECT fingerprint FROM blobs b WHERE unneeded_since <= ? AND `+unneeded+` LIMIT ?)
			RETURNING key`, now.Add(-keep).UnixMilli(), limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}
