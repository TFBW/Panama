package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func record(ctx context.Context, tx *sql.Tx, e catalogue.Event) error {
	_, err := tx.ExecContext(ctx, "INSERT INTO events (at, type, group_name, subject, actor, audited, data) VALUES (?, ?, ?, ?, ?, ?, ?)",
		e.At.UnixMilli(), e.Type, orNull(e.Group), e.Subject, e.Actor, e.Audited, e.Data.Text())
	return err
}

// changed records a change, if there was one, in the log and in a note.
func changed(ctx context.Context, tx *sql.Tx, about *subject, c *catalogue.Change) error {
	if c == nil {
		return nil
	}
	if about != nil {
		if _, err := addNote(ctx, tx, *about, c.Note); err != nil {
			return err
		}
	}
	return record(ctx, tx, c.Event)
}

func recordMissed(ctx context.Context, tx *sql.Tx, r catalogue.Removed, now time.Time) error {
	byName := func(a, b model.SubscriptionRef) int { return cmp.Compare(a.String(), b.String()) }
	for _, ref := range slices.SortedFunc(maps.Keys(r.Missed), byName) {
		if err := record(ctx, tx, catalogue.MissedEvent(ref, r.Missed[ref], now)); err != nil {
			return err
		}
	}
	return nil
}

func (c *Catalogue) Clock(ctx context.Context) (k catalogue.Clock, err error) {
	var waited int64
	err = c.read.QueryRowContext(ctx, "SELECT trusted_at, detected_at, waited FROM clock").Scan(milli{&k.Trusted}, milli{&k.Detected}, &waited)
	if errors.Is(err, sql.ErrNoRows) {
		return catalogue.Clock{}, nil
	}
	k.Waited = time.Duration(waited) * time.Millisecond
	return k, err
}

func (c *Catalogue) SetClock(ctx context.Context, k catalogue.Clock) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT OR REPLACE INTO clock VALUES (1, ?, ?, ?)", k.Trusted.UnixMilli(), orNever(k.Detected), k.Waited.Milliseconds())
		return err
	})
}

func (c *Catalogue) Record(ctx context.Context, e catalogue.Event) error {
	return c.change(ctx, func(tx *sql.Tx) error { return record(ctx, tx, e) })
}

func (c *Catalogue) Events(ctx context.Context, q catalogue.EventQuery) ([]catalogue.Event, error) {
	if q.Group != "" {
		if _, err := findGroup(ctx, c.read, q.Group); err != nil {
			return nil, err
		}
	}
	after := int64(0)
	switch {
	case q.After == catalogue.Latest:
		q.Newest, q.After, q.Limit, after = true, "", 1, 1<<62
	case q.After != "":
		var err error
		if after, err = strconv.ParseInt(q.After, 10, 64); err != nil {
			return nil, fmt.Errorf("%w: there is no event %q", model.ErrInvalid, q.After)
		}
	case q.Newest:
		after = 1 << 62
	}
	where, order := "seq > ?2", "seq"
	if q.Newest {
		where, order = "seq < ?2", "seq DESC"
	}
	if q.Group != "" {
		where += " AND group_name = ?1"
	}
	if q.Audited {
		where += " AND audited = 1"
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (e catalogue.Event, err error) {
		var id int64
		var data string
		if err := rows.Scan(&id, milli{&e.At}, &e.Type, &e.Group, &e.Subject, &e.Actor, &e.Audited, &data); err != nil {
			return e, err
		}
		e.ID = strconv.FormatInt(id, 10)
		return e, json.Unmarshal([]byte(data), &e.Data)
	}, "SELECT seq, at, type, coalesce(group_name, ''), subject, actor, audited, data FROM events WHERE "+where+" ORDER BY "+order+" LIMIT ?3", q.Group, after, q.Limit)
}

func (c *Catalogue) PruneEvents(ctx context.Context, before time.Time, limit int) (int, error) {
	var n int64
	err := c.change(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, "DELETE FROM events WHERE seq IN (SELECT seq FROM events WHERE at < ? ORDER BY at LIMIT ?)", before.UnixMilli(), limit)
		if err == nil {
			n, err = res.RowsAffected()
		}
		return err
	})
	if err != nil {
		return 0, err
	}
	return int(n), nil
}

func (c *Catalogue) Announce(ctx context.Context, now time.Time) (int, error) {
	// Working out who is late can take a while, so do that without holding
	// anybody up.
	type news struct {
		query  string
		values []any
		events []catalogue.Event
	}
	var found []news
	was := map[int64]catalogue.Announced{}
	read := func(rows *sql.Rows) (_ struct{}, err error) {
		var id int64
		var a catalogue.Announced
		err = rows.Scan(&id, &a.Health, milli{&a.Review}, &a.Overdue)
		was[id] = a
		return struct{}{}, err
	}
	if _, err := collect(ctx, c.read, read, "SELECT id, '', NULL, announced_overdue FROM publishers WHERE ended_at IS NULL AND (expected_gap_hours IS NOT NULL OR announced_overdue)"); err != nil {
		return 0, err
	}
	ps, err := collect(ctx, c.read, publisher.scan, publisher.sel()+"WHERE x.ended_at IS NULL AND (x.expected_gap_hours IS NOT NULL OR x.announced_overdue) ORDER BY g.name, c.name, x.name")
	if err != nil {
		return 0, err
	}
	for _, p := range ps {
		if is, es := p.toPublisher().Announce(was[p.id], now); len(es) > 0 {
			found = append(found, news{"UPDATE publishers SET announced_overdue = ? WHERE id = ?", []any{is.Overdue, p.id}, es})
		}
	}
	clear(was)
	if _, err := collect(ctx, c.read, read, "SELECT id, announced_health, announced_review, 0 FROM subscriptions WHERE ended_at IS NULL"); err != nil {
		return 0, err
	}
	ss, err := collect(ctx, c.read, subscribing.scan, subscribing.sel()+"WHERE x.ended_at IS NULL ORDER BY g.name, c.name, x.name")
	if err != nil {
		return 0, err
	}
	owed, err := backlogs(ctx, c.read, "1")
	if err != nil {
		return 0, err
	}
	for _, s := range ss {
		s.subscription.Backlog = owed[s.id]
		if is, es := s.toSubscription().Announce(was[s.id], now); len(es) > 0 {
			found = append(found, news{"UPDATE subscriptions SET announced_health = ?, announced_review = ? WHERE id = ?", []any{string(is.Health), orNever(is.Review), s.id}, es})
		}
	}
	if len(found) == 0 {
		return 0, nil
	}
	n := 0
	err = c.change(ctx, func(tx *sql.Tx) error {
		for _, f := range found {
			if _, err := tx.ExecContext(ctx, f.query, f.values...); err != nil {
				return err
			}
			for _, e := range f.events {
				if err := record(ctx, tx, e); err != nil {
					return err
				}
				n++
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// Who may do what

func (c *Catalogue) setAdministrator(ctx context.Context, r model.AccountRef, is bool, by catalogue.Created) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findAccount(ctx, tx, r)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "UPDATE accounts SET administrator = ?1, version = version + 1 WHERE id = ?2 AND administrator <> ?1", is, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 && is {
			return nil
		} else if n == 0 {
			return fmt.Errorf("%w: %s is not an administrator", model.ErrNotFound, r)
		}
		if !is {
			var left bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM accounts WHERE administrator AND NOT disabled)").Scan(&left); err != nil {
				return err
			} else if !left {
				return model.ErrLastAdministrator
			}
		}
		return record(ctx, tx, catalogue.AdministratorEvent(r, is, by))
	})
}

func (c *Catalogue) MakeAdministrator(ctx context.Context, r model.AccountRef, by catalogue.Created) error {
	return c.setAdministrator(ctx, r, true, by)
}

func (c *Catalogue) RemoveAdministrator(ctx context.Context, r model.AccountRef, by catalogue.Created) error {
	return c.setAdministrator(ctx, r, false, by)
}

func (c *Catalogue) Administrators(ctx context.Context) ([]model.AccountRef, error) {
	return collect(ctx, c.read, func(rows *sql.Rows) (r model.AccountRef, err error) { return r, rows.Scan(&r.Group, &r.Account) },
		"SELECT g.name, a.name FROM accounts a JOIN groups g ON g.id = a.group_id WHERE a.administrator ORDER BY g.name, a.name")
}

func (c *Catalogue) GrantRole(ctx context.Context, g catalogue.Grant) error {
	if err := g.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		group, err := findGroup(ctx, tx, g.Group)
		if err != nil {
			return err
		}
		account, err := findAccount(ctx, tx, g.Account)
		if err != nil {
			return model.AtField("account", err)
		}
		if _, err := insert(ctx, tx, fmt.Sprintf("%s has that role", g.Account), "INSERT INTO grants (id, account_id, group_id, role, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?)",
			g.ID, account, group, g.Role, g.Created.At.UnixMilli(), g.Created.By); err != nil {
			return err
		}
		return record(ctx, tx, g.Creation())
	})
}

func (c *Catalogue) grants(ctx context.Context, q querier, where string, args ...any) ([]catalogue.Grant, error) {
	return collect(ctx, q, func(rows *sql.Rows) (g catalogue.Grant, err error) {
		return g, rows.Scan(&g.ID, &g.Account.Group, &g.Account.Account, &g.Role, &g.Group, milli{&g.Created.At}, &g.Created.By)
	}, `SELECT x.id, ag.name, a.name, x.role, g.name, x.created_at, x.created_by FROM grants x JOIN groups g ON g.id = x.group_id
	    JOIN accounts a ON a.id = x.account_id JOIN groups ag ON ag.id = a.group_id WHERE `+where+" ORDER BY x.seq", args...)
}

func (c *Catalogue) RevokeRole(ctx context.Context, group, id string, by catalogue.Created) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		if _, err := findGroup(ctx, tx, group); err != nil {
			return err
		}
		found, err := c.grants(ctx, tx, "g.name = ? AND x.id = ?", group, id)
		if err != nil {
			return err
		} else if len(found) == 0 {
			return fmt.Errorf("%w: role %s", model.ErrNotFound, id)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM grants WHERE id = ?", id); err != nil {
			return err
		}
		return record(ctx, tx, found[0].Revocation(by))
	})
}

func (c *Catalogue) ListGrants(ctx context.Context, group string) ([]catalogue.Grant, error) {
	if _, err := findGroup(ctx, c.read, group); err != nil {
		return nil, err
	}
	return c.grants(ctx, c.read, "g.name = ?", group)
}

func (c *Catalogue) Manages(ctx context.Context, a model.AccountRef, group string) (bool, error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return false, err
	}
	if _, err := findGroup(ctx, c.read, group); err != nil {
		return false, err
	}
	return manages(ctx, c.read, account, group)
}

func manages(ctx context.Context, q querier, account int64, group string) (ok bool, err error) {
	err = q.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE id = ?1 AND administrator)
		OR EXISTS (SELECT 1 FROM grants x JOIN groups g ON g.id = x.group_id WHERE x.account_id = ?1 AND g.name = ?2 AND x.role = ?3)`,
		account, group, catalogue.ChannelManager).Scan(&ok)
	return ok, err
}
