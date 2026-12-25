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

const selectWork = `
	SELECT w.id, g.name, c.name, s.name, ag.name, a.name, w.worker, w.claimed_at,
		(SELECT count(*) FROM work WHERE subscription_id = w.subscription_id AND message_seq = w.message_seq),
		` + pendingColumns + `
	FROM work w JOIN deliveries d ON d.subscription_id = w.subscription_id AND d.message_seq = w.message_seq
	JOIN messages m ON m.seq = w.message_seq JOIN publishers p ON p.id = m.publisher_id JOIN blobs b ON b.fingerprint = m.fingerprint
	JOIN subscriptions s ON s.id = w.subscription_id JOIN channels c ON c.id = s.channel_id JOIN groups g ON g.id = c.group_id
	JOIN accounts a ON a.id = w.account_id JOIN groups ag ON ag.id = a.group_id
	WHERE w.ended_at IS NULL `

func scanWork(rows *sql.Rows) (w catalogue.Work, err error) {
	var claimed int64
	w.Pending, err = scanPendingAfter(rows, &w.Item, &w.Subscription.Group, &w.Subscription.Channel, &w.Subscription.Subscription,
		&w.Account.Group, &w.Account.Account, &w.Worker, &claimed, &w.Claims)
	w.Claimed = time.UnixMilli(claimed)
	return w, err
}

func isQueue(ctx context.Context, q querier, subscription int64) (queue bool, err error) {
	err = q.QueryRowContext(ctx, "SELECT queue FROM subscriptions WHERE id = ?", subscription).Scan(&queue)
	return queue, err
}

// oldest finds the first message in a queue.
func oldest(ctx context.Context, q querier, r catalogue.Claim) (subscription, message int64, found bool, err error) {
	if subscription, err = findSubscription(ctx, q, r.Account, r.Subscription); err != nil {
		return 0, 0, false, err
	}
	if queue, err := isQueue(ctx, q, subscription); err != nil {
		return 0, 0, false, err
	} else if !queue {
		return 0, 0, false, fmt.Errorf("%w: %s", model.ErrNotQueue, r.Subscription)
	}
	err = q.QueryRowContext(ctx, "SELECT message_seq FROM deliveries WHERE subscription_id = ? AND state = 'pending' ORDER BY message_seq LIMIT 1", subscription).Scan(&message)
	if errors.Is(err, sql.ErrNoRows) {
		return subscription, 0, false, nil
	}
	return subscription, message, err == nil, err
}

func (c *Catalogue) Claim(ctx context.Context, r catalogue.Claim) (w catalogue.Work, ok bool, err error) {
	if err := r.Check(); err != nil {
		return w, false, err
	}
	// Idle workers ask often, so do not make them all queue for the right to
	// write just to learn that there is nothing.
	if _, _, found, err := oldest(ctx, c.read, r); err != nil || !found {
		return w, false, err
	}
	err = c.change(ctx, func(tx *sql.Tx) error {
		subscription, message, found, err := oldest(ctx, tx, r)
		if err != nil || !found {
			return err // somebody else was quicker
		}
		account, err := findAccount(ctx, tx, r.Account)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET state = 'claimed' WHERE subscription_id = ? AND message_seq = ?", subscription, message); err != nil {
			return err
		}
		id := catalogue.NewID(r.At)
		if _, err := tx.ExecContext(ctx, "INSERT INTO work (id, subscription_id, message_seq, account_id, worker, claimed_at) VALUES (?, ?, ?, ?, ?, ?)",
			id, subscription, message, account, r.Worker, r.At.UnixMilli()); err != nil {
			return err
		}
		ok = true
		w, err = one(ctx, tx, "work item "+id, scanWork, selectWork+"AND w.id = ?", id)
		return err
	})
	if err != nil {
		return catalogue.Work{}, false, err
	}
	return w, ok, nil
}

func (c *Catalogue) Work(ctx context.Context, by model.AccountRef, limit int) ([]catalogue.Work, error) {
	account, err := findAccount(ctx, c.read, by)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, scanWork, selectWork+"AND w.account_id = ? ORDER BY w.seq LIMIT ?", account, limit)
}

func (c *Catalogue) Claimed(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, limit int) ([]catalogue.Work, error) {
	id, err := findSubscriptionFor(ctx, c.read, by, s, true)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, scanWork, selectWork+"AND w.subscription_id = ? ORDER BY w.seq LIMIT ?", id, limit)
}

func (c *Catalogue) FetchWork(ctx context.Context, by model.AccountRef, item string, at time.Time) (w catalogue.Work, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, by)
		if err != nil {
			return err
		}
		if w, err = one(ctx, tx, "work item "+item, scanWork, selectWork+"AND w.id = ? AND w.account_id = ?", item, account); err != nil {
			return err
		}
		if _, err := findSubscription(ctx, tx, by, w.Subscription); err != nil {
			return err
		}
		w.Fetched = time.UnixMilli(at.UnixMilli())
		var subscription int64
		if err := tx.QueryRowContext(ctx, `
			UPDATE deliveries SET first_fetched = coalesce(first_fetched, ?1), last_fetched = ?1
			WHERE (subscription_id, message_seq) = (SELECT subscription_id, message_seq FROM work WHERE id = ?2)
			RETURNING subscription_id`, at.UnixMilli(), item).Scan(&subscription); err != nil {
			return err
		}
		return fetched(ctx, tx, subscription, at)
	})
	if err != nil {
		return catalogue.Work{}, err
	}
	return w, nil
}

func (c *Catalogue) FinishWork(ctx context.Context, by model.AccountRef, item string, fp *model.Fingerprint, at time.Time) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, by)
		if err != nil {
			return err
		}
		var subscription, message int64
		var outcome, actual string
		err = tx.QueryRowContext(ctx, `
			SELECT w.subscription_id, w.message_seq, coalesce(w.outcome, ''), m.fingerprint
			FROM work w JOIN messages m ON m.seq = w.message_seq WHERE w.id = ? AND w.account_id = ?`, item, account).
			Scan(&subscription, &message, &outcome, &actual)
		switch {
		case errors.Is(err, sql.ErrNoRows), err == nil && outcome == "requeued":
			return fmt.Errorf("%w: work item %s", model.ErrNotFound, item)
		case err != nil:
			return err
		case fp != nil && fp.String() != actual:
			return model.ErrMismatch
		case outcome == "finished":
			return nil
		case outcome == "expired":
			return settled("missed")
		}
		if _, err := tx.ExecContext(ctx, "UPDATE work SET ended_at = ?, outcome = 'finished' WHERE id = ?", at.UnixMilli(), item); err != nil {
			return err
		}
		return acknowledge(ctx, tx, subscription, message, at)
	})
}

func (c *Catalogue) Requeue(ctx context.Context, by model.AccountRef, s model.SubscriptionRef, message string, at time.Time) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findSubscriptionFor(ctx, tx, by, s, true)
		if err != nil {
			return err
		}
		queue, err := isQueue(ctx, tx, id)
		if err != nil {
			return err
		}
		seq, state, fp, err := findDelivery(ctx, tx, id, message)
		switch {
		case err != nil:
			return err
		case !queue && state != "claimed":
			return fmt.Errorf("%w: %s", model.ErrNotQueue, s)
		case state == "pending":
			return nil
		case state != "claimed" && state != "acknowledged":
			return settled(state)
		}
		var held bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM blobs WHERE fingerprint = ?)", fp).Scan(&held); err != nil {
			return err
		} else if !held {
			return fmt.Errorf("%w: its content is no longer kept", model.ErrSettled)
		}
		if _, err := tx.ExecContext(ctx, "UPDATE work SET ended_at = ?, outcome = 'requeued' WHERE subscription_id = ? AND message_seq = ? AND ended_at IS NULL", at.UnixMilli(), id, seq); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "UPDATE messages SET needs_content = 1 WHERE seq = ?", seq); err != nil {
			return err
		}
		if err := needed(ctx, tx, fp); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE deliveries SET state = 'pending', settled_at = NULL, requeued_at = ? WHERE subscription_id = ? AND message_seq = ?", at.UnixMilli(), id, seq)
		return err
	})
}
