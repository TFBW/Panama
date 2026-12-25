package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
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

// giveUp makes messages let go of their content. Whoever is still owed one has
// missed it.
func giveUp(ctx context.Context, tx *sql.Tx, now time.Time, messages []int64, out *catalogue.Removed) error {
	for _, m := range messages {
		if _, err := tx.ExecContext(ctx, "UPDATE messages SET needs_content = 0 WHERE seq = ?", m); err != nil {
			return err
		}
		type missed struct {
			id  int64
			ref model.SubscriptionRef
		}
		found, err := collect(ctx, tx, func(rows *sql.Rows) (m missed, err error) {
			return m, rows.Scan(&m.id, &m.ref.Group, &m.ref.Channel, &m.ref.Subscription)
		}, `SELECT s.id, g.name, c.name, s.name FROM deliveries d JOIN subscriptions s ON s.id = d.subscription_id
		    JOIN channels c ON c.id = s.channel_id JOIN groups g ON g.id = c.group_id
		    WHERE d.message_seq = ? AND d.settled_at IS NULL`, m)
		if err != nil {
			return err
		}
		for _, f := range found {
			if _, err := tx.ExecContext(ctx, "UPDATE work SET ended_at = ?, outcome = 'missed' WHERE subscription_id = ? AND message_seq = ? AND ended_at IS NULL", now.UnixMilli(), f.id, m); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE deliveries SET state = 'missed', settled_at = ? WHERE subscription_id = ? AND message_seq = ?", now.UnixMilli(), f.id, m); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE subscriptions SET missed_at = max(?, coalesce(missed_at, 0)), misses = misses + 1 WHERE id = ?", now.UnixMilli(), f.id); err != nil {
				return err
			}
			if out.Missed == nil {
				out.Missed = map[model.SubscriptionRef]int{}
			}
			out.Missed[f.ref]++
		}
	}
	return nil
}

// kept fails if a message has let go of its content. Some other message may
// still have the same.
func kept(ctx context.Context, q querier, message int64) error {
	var kept, withdrawn bool
	if err := q.QueryRowContext(ctx, "SELECT needs_content, withdrawn_at IS NOT NULL FROM messages WHERE seq = ?", message).Scan(&kept, &withdrawn); err != nil {
		return err
	} else if withdrawn {
		return fmt.Errorf("%w: it was withdrawn", model.ErrSettled)
	} else if !kept {
		return fmt.Errorf("%w: its content is no longer kept", model.ErrSettled)
	}
	return nil
}

// unneeded is a condition on a row of blobs, called b.
const unneeded = `
	NOT EXISTS (SELECT 1 FROM staging WHERE fingerprint = b.fingerprint AND published = 0)
	AND NOT EXISTS (SELECT 1 FROM messages WHERE fingerprint = b.fingerprint AND needs_content = 1)`

// forget deletes the row of some content, if nothing needs it.
func forget(ctx context.Context, tx *sql.Tx, fingerprint string, out *catalogue.Removed) error {
	var k content.Key
	var n int64
	err := tx.QueryRowContext(ctx, "DELETE FROM blobs AS b WHERE fingerprint = ? AND "+unneeded+" RETURNING key, length", fingerprint).Scan(&k, &n)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	out.Files, out.Bytes = append(out.Files, k), out.Bytes+n
	return err
}

type held struct {
	message     int64
	fingerprint string
	length      int64
	published   int64
}

func scanHeld(rows *sql.Rows) (h held, err error) {
	return h, rows.Scan(&h.message, &h.fingerprint, &h.length, &h.published)
}

func (c *Catalogue) Shred(ctx context.Context, now time.Time) (out catalogue.Removed, next time.Time, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		due, err := collect(ctx, tx, scanHeld, `
			SELECT m.seq, m.fingerprint, m.length, m.published_at FROM channels c JOIN messages m ON m.channel_id = c.id AND m.needs_content = 1
			WHERE c.max_days IS NOT NULL AND m.published_at <= ? - c.max_days * ? ORDER BY m.seq`, now.UnixMilli(), dayMilli)
		if err != nil {
			return err
		}
		for _, h := range due {
			if err := giveUp(ctx, tx, now, []int64{h.message}, &out); err != nil {
				return err
			}
			if err := forget(ctx, tx, h.fingerprint, &out); err != nil {
				return err
			}
		}
		if err := recordMissed(ctx, tx, out, now); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `
			SELECT min((SELECT min(published_at) FROM messages WHERE channel_id = c.id AND needs_content = 1) + c.max_days * ?)
			FROM channels c WHERE c.max_days IS NOT NULL`, dayMilli).Scan(milli{&next})
	})
	if err != nil {
		return catalogue.Removed{}, time.Time{}, err
	}
	return out, next, nil
}

// These are conditions on a row of messages called m, and its channel c. The
// parameters are the time, and the length of a day.
const (
	// unmissed is true if it has no guarantee, and nobody would miss it.
	unmissed = `(m.published_at <= ?1 - c.min_days * ?2 AND m.owed = 0)`

	// unguarded is true if it has no guarantee, whoever would miss it.
	unguarded = `(
		m.published_at <= ?1 - c.min_days * ?2
		AND (m.owed = 0 OR NOT EXISTS (
			SELECT 1 FROM deliveries d WHERE d.message_seq = m.seq AND d.settled_at IS NULL AND ?1 - c.min_days * ?2 < coalesce(
				(SELECT claimed_at FROM work w WHERE w.subscription_id = d.subscription_id AND w.message_seq = d.message_seq AND w.ended_at IS NULL),
				d.requeued_at, m.published_at))))`

	// ripe is true if it is unguarded, and either nobody would miss it, or it has
	// a deadline.
	ripe = `(` + unguarded + ` AND (m.owed = 0 OR c.max_days IS NOT NULL))`
)

// giveable selects messages whose content can go, because the condition is true
// of every message that has it, and nobody has it staged.
func giveable(condition string) string {
	return `FROM messages m JOIN channels c ON c.id = m.channel_id
		WHERE m.needs_content = 1 AND ` + condition + `
		AND NOT EXISTS (SELECT 1 FROM staging WHERE fingerprint = m.fingerprint AND published = 0)
		AND NOT EXISTS (
			SELECT 1 FROM messages o WHERE o.fingerprint = m.fingerprint AND o.needs_content = 1 AND o.seq <> m.seq
			AND NOT EXISTS (SELECT 1 FROM messages m JOIN channels c ON c.id = m.channel_id WHERE m.seq = o.seq AND ` + condition + `))`
}

// reclaimable returns how much content meets a condition.
func reclaimable(ctx context.Context, q querier, now time.Time, condition string) (n int64, err error) {
	err = q.QueryRowContext(ctx, "SELECT coalesce(sum(length), 0) FROM (SELECT DISTINCT m.fingerprint, m.length "+giveable(condition)+")", now.UnixMilli(), dayMilli).Scan(&n)
	return n, err
}

// last is true of the message that lets go of its content last, among all that
// have the same: the one that is due the latest.
const last = `NOT EXISTS (
	SELECT 1 FROM messages o JOIN channels oc ON oc.id = o.channel_id
	WHERE o.fingerprint = m.fingerprint AND o.needs_content = 1 AND o.seq <> m.seq
	AND (o.published_at + iif(o.owed > 0, coalesce(oc.max_days, oc.min_days), oc.min_days) * ?2, o.seq)
	  > (m.published_at + iif(m.owed > 0, coalesce(c.max_days, c.min_days), c.min_days) * ?2, m.seq))`

// A lane is the messages of one channel that can be given up, in the order in
// which they are due, which is that in which they were published. There are two
// for each channel, because it makes a difference whether somebody is owed one.
type lane struct {
	channel  int64
	owed     bool
	lifetime int64 // from being published to being due, in milliseconds
	ready    []held
	at, seq  int64 // of the first that is ready; or if there is none, all others come after this
	ended    bool  // there are no more to read
}

// key is where a lane stands among the others.
func (l *lane) compare(o *lane) int {
	return cmp.Or(cmp.Compare(l.at+l.lifetime, o.at+o.lifetime), cmp.Compare(l.seq, o.seq))
}

// byDueDate passes content that meets a condition to more, in the order in which
// it is due, until more returns false. See catalogue.Retention.Due.
//
// It reads a little of each channel at a time, because there can be a great many
// messages, and usually the first few are enough.
func byDueDate(ctx context.Context, tx *sql.Tx, now time.Time, condition string, more func(held) bool) error {
	const few = 100
	lanes, err := collect(ctx, tx, func(rows *sql.Rows) (*lane, error) {
		l := &lane{seq: -1}
		return l, rows.Scan(&l.channel, &l.owed, &l.lifetime, &l.at)
	}, `SELECT id, owed, lifetime, first FROM (
			SELECT id, 0 AS owed, min_days, min_days * ?2 AS lifetime,
				(SELECT min(published_at) FROM messages WHERE channel_id = c.id AND needs_content = 1 AND owed = 0) AS first
			FROM channels c
			UNION ALL
			SELECT id, 1, min_days, coalesce(max_days, min_days) * ?2,
				(SELECT min(published_at) FROM messages WHERE channel_id = c.id AND needs_content = 1 AND owed > 0)
			FROM channels c)
		WHERE first <= ?1 - min_days * ?2`, now.UnixMilli(), dayMilli)
	if err != nil {
		return err
	}
	for len(lanes) > 0 {
		l := slices.MinFunc(lanes, (*lane).compare)
		if len(l.ready) == 0 && !l.ended {
			which := " AND m.owed = 0"
			if l.owed {
				which = " AND m.owed > 0"
			}
			l.ready, err = collect(ctx, tx, scanHeld, "SELECT m.seq, m.fingerprint, m.length, m.published_at "+giveable(condition)+" AND "+last+which+`
				AND m.channel_id = ?3 AND m.published_at <= ?1 - c.min_days * ?2 AND (m.published_at, m.seq) > (?4, ?5)
				ORDER BY m.published_at, m.seq LIMIT ?6`, now.UnixMilli(), dayMilli, l.channel, l.at, l.seq, few)
			if err != nil {
				return err
			}
			l.ended = len(l.ready) < few
		} else if len(l.ready) > 0 {
			if !more(l.ready[0]) {
				return nil
			}
			l.ready = l.ready[1:]
		}
		if len(l.ready) > 0 {
			l.at, l.seq = l.ready[0].published, l.ready[0].message
		} else if l.ended {
			lanes = slices.DeleteFunc(lanes, func(o *lane) bool { return o == l })
		}
	}
	return nil
}

func (c *Catalogue) Reclaim(ctx context.Context, now time.Time, bytes int64) (out catalogue.Removed, ok bool, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		var chosen []string
		seen := map[string]bool{}
		found := int64(0)
		for _, condition := range []string{ripe, unguarded} {
			if found >= bytes {
				break
			}
			err := byDueDate(ctx, tx, now, condition, func(h held) bool {
				if !seen[h.fingerprint] {
					seen[h.fingerprint] = true
					chosen = append(chosen, h.fingerprint)
					found += h.length
				}
				return found < bytes
			})
			if err != nil {
				return err
			}
		}
		if ok = found >= bytes; !ok {
			return nil
		}
		for _, fp := range chosen {
			ms, err := collect(ctx, tx, func(rows *sql.Rows) (m int64, err error) { return m, rows.Scan(&m) }, "SELECT seq FROM messages WHERE fingerprint = ? AND needs_content = 1", fp)
			if err != nil {
				return err
			}
			if err := giveUp(ctx, tx, now, ms, &out); err != nil {
				return err
			}
			if err := forget(ctx, tx, fp, &out); err != nil {
				return err
			}
		}
		if len(out.Files) == 0 {
			return nil
		}
		if err := recordMissed(ctx, tx, out, now); err != nil {
			return err
		}
		return record(ctx, tx, catalogue.ReclaimedEvent(out, now))
	})
	if err != nil {
		return catalogue.Removed{}, false, err
	}
	return out, ok, nil
}

func (c *Catalogue) TakeGarbage(ctx context.Context, limit int) (keys []content.Key, err error) {
	err = c.change(ctx, func(tx *sql.Tx) error {
		keys, err = collect(ctx, tx, scanKey, `
			DELETE FROM blobs WHERE fingerprint IN (SELECT fingerprint FROM blobs b WHERE `+unneeded+` LIMIT ?) RETURNING key`, limit)
		return err
	})
	if err != nil {
		return nil, err
	}
	return keys, nil
}
