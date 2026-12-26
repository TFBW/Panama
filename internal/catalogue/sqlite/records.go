package sqlite

import (
	"cmp"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// milli reads a time, which is zero if the database has NULL.
type milli struct{ t *time.Time }

// list is for a column that has some texts, as JSON. None is nil.
type list struct{ of *[]string }

func (l list) Scan(v any) error {
	*l.of = nil
	text, ok := v.(string)
	if !ok {
		return fmt.Errorf("%T is not text", v)
	}
	if err := json.Unmarshal([]byte(text), l.of); err != nil {
		return err
	}
	if len(*l.of) == 0 {
		*l.of = nil
	}
	return nil
}

func (l list) Value() (driver.Value, error) {
	b, err := json.Marshal(append([]string{}, *l.of...))
	return string(b), err
}

func (m milli) Scan(v any) error {
	switch v := v.(type) {
	case nil:
		*m.t = time.Time{}
	case int64:
		*m.t = time.UnixMilli(v)
	default:
		return fmt.Errorf("%v is not a time", v)
	}
	return nil
}

// orNever is the opposite.
func orNever(t time.Time) any {
	if t.IsZero() {
		return nil
	}
	return t.UnixMilli()
}

// one returns the only row of a query, or fails with model.ErrNotFound.
func one[T any](ctx context.Context, q querier, what string, scan func(*sql.Rows) (T, error), query string, args ...any) (T, error) {
	var none T
	found, err := collect(ctx, q, scan, query, args...)
	if err != nil {
		return none, err
	} else if len(found) == 0 {
		return none, fmt.Errorf("%w: %s", model.ErrNotFound, what)
	}
	return found[0], nil
}

// update changes a row if it is still the version that the caller read.
func update(ctx context.Context, tx *sql.Tx, what, table, columns string, id, version int64, args ...any) error {
	res, err := tx.ExecContext(ctx, "UPDATE "+table+" SET "+columns+", version = version + 1 WHERE id = ? AND version = ?", append(args, id, version)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("%s: %w", what, model.ErrStale)
	}
	return nil
}

// Groups

const selectGroup = "SELECT name, title, team, contact, created_at, created_by, version FROM groups "

func scanGroup(rows *sql.Rows) (g catalogue.Group, err error) {
	var at int64
	err = rows.Scan(&g.Name, &g.Title, &g.Team, &g.Contact, &at, &g.Created.By, &g.Version)
	g.Created.At = time.UnixMilli(at)
	return g, err
}

func (c *Catalogue) CreateGroup(ctx context.Context, g catalogue.Group) error {
	if err := g.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		if err := createGroup(ctx, tx, g); err != nil {
			return err
		}
		return record(ctx, tx, g.Creation())
	})
}

func createGroup(ctx context.Context, tx *sql.Tx, g catalogue.Group) error {
	_, err := insert(ctx, tx, "group "+g.Name,
		"INSERT INTO groups (name, title, team, contact, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?)",
		g.Name, g.Title, g.Team, g.Contact, g.Created.At.UnixMilli(), g.Created.By)
	return err
}

func (c *Catalogue) GetGroup(ctx context.Context, name string) (catalogue.Group, error) {
	return one(ctx, c.read, "group "+name, scanGroup, selectGroup+"WHERE name = ?", name)
}

func (c *Catalogue) ListGroups(ctx context.Context, p catalogue.Page) ([]catalogue.Group, error) {
	return collect(ctx, c.read, scanGroup, selectGroup+"WHERE name > ? ORDER BY name LIMIT ?", p.After, p.Limit)
}

func (c *Catalogue) UpdateGroup(ctx context.Context, g catalogue.Group, by catalogue.Created) error {
	if err := g.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findGroup(ctx, tx, g.Name)
		if err != nil {
			return err
		}
		old, err := one(ctx, tx, "group "+g.Name, scanGroup, selectGroup+"WHERE id = ?", id)
		if err != nil {
			return err
		}
		if err := update(ctx, tx, "group "+g.Name, "groups", "title = ?, team = ?, contact = ?", id, g.Version, g.Title, g.Team, g.Contact); err != nil {
			return err
		}
		return changed(ctx, tx, nil, g.Change(old, by))
	})
}

// Accounts

const accountColumns = `g.name, a.name, a.title, a.kind, a.team, a.contact, a.staging_quota, a.believed_from, a.disabled, a.administrator, a.created_at, a.created_by, a.version, a.seen_at
	FROM accounts a JOIN groups g ON g.id = a.group_id `

const selectAccount = "SELECT " + accountColumns

func scanAccount(rows *sql.Rows) (catalogue.Account, error) { return scanAccountAfter(rows) }

// scanAccountAfter reads the accountColumns, and whatever comes before them.
func scanAccountAfter(rows *sql.Rows, before ...any) (a catalogue.Account, err error) {
	return a, rows.Scan(append(before, &a.Group, &a.Account, &a.Title, &a.Kind, &a.Team, &a.Contact, &a.StagingQuota, list{&a.BelievedFrom}, &a.Disabled, &a.Administrator,
		milli{&a.Created.At}, &a.Created.By, &a.Version, milli{&a.LastSeen})...)
}

func (c *Catalogue) CreateAccount(ctx context.Context, a catalogue.Account) error {
	if err := a.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		if err := createAccount(ctx, tx, a); err != nil {
			return err
		}
		return record(ctx, tx, a.Creation())
	})
}

func createAccount(ctx context.Context, tx *sql.Tx, a catalogue.Account) error {
	group, err := findGroup(ctx, tx, a.Group)
	if err != nil {
		return err
	}
	_, err = insert(ctx, tx, "account "+a.String(),
		`INSERT INTO accounts (group_id, name, title, kind, team, contact, staging_quota, believed_from, disabled, created_at, created_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		group, a.Account, a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, list{&a.BelievedFrom}, a.Disabled, a.Created.At.UnixMilli(), a.Created.By)
	return err
}

func (c *Catalogue) GetAccount(ctx context.Context, r model.AccountRef) (catalogue.Account, error) {
	return one(ctx, c.read, "account "+r.String(), scanAccount, selectAccount+"WHERE g.name = ? AND a.name = ?", r.Group, r.Account)
}

func (c *Catalogue) ListAccounts(ctx context.Context, group string, p catalogue.Page) ([]catalogue.Account, error) {
	id, err := findGroup(ctx, c.read, group)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, scanAccount, selectAccount+"WHERE a.group_id = ? AND a.name > ? ORDER BY a.name LIMIT ?", id, p.After, p.Limit)
}

func (c *Catalogue) UpdateAccount(ctx context.Context, a catalogue.Account, by catalogue.Created) error {
	if err := a.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findAccount(ctx, tx, a.AccountRef)
		if err != nil {
			return err
		}
		old, err := one(ctx, tx, "account "+a.String(), scanAccount, selectAccount+"WHERE a.id = ?", id)
		if err != nil {
			return err
		}
		if err := update(ctx, tx, "account "+a.String(), "accounts", "title = ?, kind = ?, team = ?, contact = ?, staging_quota = ?, believed_from = ?, disabled = ?",
			id, a.Version, a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, list{&a.BelievedFrom}, a.Disabled); err != nil {
			return err
		}
		if err := signOut(ctx, tx, id, a); err != nil {
			return err
		}
		if err := notLast(ctx, tx); err != nil {
			return err
		}
		return changed(ctx, tx, nil, a.Change(old, by))
	})
}

// notLast fails if nobody is left who is an administrator and can sign in. A
// server that never had one is no worse off.
func notLast(ctx context.Context, tx *sql.Tx) error {
	var last bool
	err := tx.QueryRowContext(ctx, `
		SELECT EXISTS (SELECT 1 FROM accounts WHERE administrator) AND NOT EXISTS (SELECT 1 FROM accounts WHERE administrator AND NOT disabled)`).Scan(&last)
	if err == nil && last {
		err = model.ErrLastAdministrator
	}
	return err
}

func (c *Catalogue) Roles(ctx context.Context, r model.AccountRef) ([]catalogue.Role, error) {
	id, err := findAccount(ctx, c.read, r)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (r catalogue.Role, err error) { return r, rows.Scan(&r.Role, &r.On) }, `
		SELECT x.role, g.name FROM grants x JOIN groups g ON g.id = x.group_id WHERE x.account_id = ?1
		UNION ALL
		SELECT DISTINCT 'publisher', g.name || '/' || c.name
		FROM publisher_accounts x JOIN publishers p ON p.id = x.publisher_id JOIN channels c ON c.id = p.channel_id JOIN groups g ON g.id = c.group_id
		WHERE x.account_id = ?1 AND p.ended_at IS NULL
		UNION ALL
		SELECT 'subscriber', g.name || '/' || c.name || '/' || s.name
		FROM subscription_accounts x JOIN subscriptions s ON s.id = x.subscription_id JOIN channels c ON c.id = s.channel_id JOIN groups g ON g.id = c.group_id
		WHERE x.account_id = ?1 AND s.ended_at IS NULL
		ORDER BY 1, 2`, id)
}

func (c *Catalogue) IsPublisher(ctx context.Context, a model.AccountRef) (ok bool, err error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return false, err
	}
	err = c.read.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM publisher_accounts x JOIN publishers p ON p.id = x.publisher_id WHERE x.account_id = ? AND p.ended_at IS NULL)", account).Scan(&ok)
	return ok, err
}

// Channels

const selectChannel = `
	SELECT g.name, c.name, c.title, c.purpose, c.team, c.contact, c.content, c.min_days, c.max_days, c.alert_after_days, c.name_pattern, c.name_template, c.names_unique, c.name_time_zone, c.open, c.max_file_bytes,
		c.stage, c.notice, c.withdrawals, c.published, c.created_at, c.created_by, c.version,
		(SELECT count(*) FROM subscriptions WHERE channel_id = c.id AND ended_at IS NULL AND courtesy = 0)
	FROM channels c JOIN groups g ON g.id = c.group_id `

func scanChannel(rows *sql.Rows) (c catalogue.Channel, err error) {
	return c, rows.Scan(&c.Group, &c.Channel, &c.Title, &c.Purpose, &c.Team, &c.Contact, &c.Content, &c.MinDays, &c.MaxDays, &c.AlertAfterDays,
		&c.Naming.Pattern, &c.Naming.Template, &c.Naming.Unique, &c.Naming.TimeZone, &c.Open, &c.MaxFile, &c.Stage, &c.Notice, &c.Withdrawals, &c.Published,
		milli{&c.Created.At}, &c.Created.By, &c.Version, &c.Readers)
}

func (c *Catalogue) CreateChannel(ctx context.Context, ch catalogue.Channel) error {
	ch.Stage = cmp.Or(ch.Stage, catalogue.Active)
	if err := ch.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		if err := createChannel(ctx, tx, ch); err != nil {
			return err
		}
		return record(ctx, tx, ch.Creation())
	})
}

func createChannel(ctx context.Context, tx *sql.Tx, ch catalogue.Channel) error {
	group, err := findGroup(ctx, tx, ch.Group)
	if err != nil {
		return err
	}
	_, err = insert(ctx, tx, "channel "+ch.String(),
		`INSERT INTO channels (group_id, name, title, purpose, team, contact, content, min_days, max_days, alert_after_days, stage, notice, created_at, created_by,
			name_pattern, name_template, names_unique, name_time_zone, open, max_file_bytes)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		group, ch.Channel, ch.Title, ch.Purpose, ch.Team, ch.Contact, ch.Content, ch.MinDays, ch.MaxDays, ch.AlertAfterDays, ch.Stage, ch.Notice, ch.Created.At.UnixMilli(), ch.Created.By,
		ch.Naming.Pattern, ch.Naming.Template, ch.Naming.Unique, ch.Naming.TimeZone, ch.Open, ch.MaxFile)
	return err
}

func (c *Catalogue) GetChannel(ctx context.Context, r model.ChannelRef) (catalogue.Channel, error) {
	return one(ctx, c.read, "channel "+r.String(), scanChannel, selectChannel+"WHERE g.name = ? AND c.name = ?", r.Group, r.Channel)
}

func (c *Catalogue) ListChannels(ctx context.Context, group string, p catalogue.Page) ([]catalogue.Channel, error) {
	id, err := findGroup(ctx, c.read, group)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, scanChannel, selectChannel+"WHERE c.group_id = ? AND c.name > ? ORDER BY c.name LIMIT ?", id, p.After, p.Limit)
}

func (c *Catalogue) UpdateChannel(ctx context.Context, ch catalogue.Channel, by catalogue.Created) error {
	if err := ch.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findChannel(ctx, tx, ch.ChannelRef)
		if err != nil {
			return err
		}
		old, err := one(ctx, tx, "channel "+ch.String(), scanChannel, selectChannel+"WHERE c.id = ?", id)
		if err != nil {
			return err
		}
		if err := update(ctx, tx, "channel "+ch.String(), "channels", "title = ?, purpose = ?, team = ?, contact = ?, content = ?, min_days = ?, max_days = ?, alert_after_days = ?, stage = ?, notice = ?, name_pattern = ?, name_template = ?, names_unique = ?, name_time_zone = ?, open = ?, max_file_bytes = ?",
			id, ch.Version, ch.Title, ch.Purpose, ch.Team, ch.Contact, ch.Content, ch.MinDays, ch.MaxDays, ch.AlertAfterDays, ch.Stage, ch.Notice,
			ch.Naming.Pattern, ch.Naming.Template, ch.Naming.Unique, ch.Naming.TimeZone, ch.Open, ch.MaxFile); err != nil {
			return err
		}
		if err := changed(ctx, tx, &subject{channel: id}, ch.Change(old, by)); err != nil {
			return err
		}
		if ch.Stage.Collecting() {
			return nil
		}
		return cancel(ctx, tx, by.At, "d.subscription_id IN (SELECT id FROM subscriptions WHERE channel_id = ?)", id)
	})
}

// Publishers and subscriptions, which are much alike

// relation is what they have in common. Of the last two, only the one for its
// kind is used, and only for what is not in common.
type relation struct {
	id           int64
	name         string
	about        catalogue.About
	accounts     []model.AccountRef
	created      catalogue.Created
	version      int64
	publisher    catalogue.Publisher
	subscription catalogue.Subscription
}

// kind is a kind of relation. It names the tables.
type kind string

const (
	publisher   kind = "publisher"
	subscribing kind = "subscription"
)

// columns are those that can be set.
func (k kind) columns() []string {
	common := []string{"title", "purpose", "team", "contact"}
	if k == subscribing {
		return append(common, "depends", "queue", "backlog", "courtesy", "review_by")
	}
	return append(common, "expected_gap_hours")
}

func (k kind) values(r relation) []any {
	common := []any{r.about.Title, r.about.Purpose, r.about.Team, r.about.Contact}
	if k == subscribing {
		return append(common, r.subscription.Depends, r.subscription.Queue, r.subscription.Earlier, r.subscription.Courtesy, orNever(r.subscription.ReviewBy))
	}
	return append(common, r.publisher.ExpectedGapHours)
}

// sel is how to read everything but the accounts, and scan reads it.
func (k kind) sel() string {
	own := "x.expected_gap_hours, x.last_published_at, x.messages, x.bytes, x.ended_at, c.stage"
	if k == subscribing {
		own = `x.depends, x.queue, x.backlog, x.courtesy, x.review_by, x.silenced_until, x.seen_at, x.fetched_at, x.acknowledged_at, x.missed_at, x.acknowledgements, x.misses,
			c.min_days, c.max_days, c.alert_after_days, x.ended_at`
	}
	return fmt.Sprintf(`SELECT g.name, c.name, x.id, x.name, x.title, x.purpose, x.team, x.contact, x.created_at, x.created_by, x.version, %s
		FROM %ss x JOIN channels c ON c.id = x.channel_id JOIN groups g ON g.id = c.group_id `, own, k)
}

func (k kind) scan(rows *sql.Rows) (r relation, err error) {
	var ch model.ChannelRef
	into := []any{&ch.Group, &ch.Channel, &r.id, &r.name, &r.about.Title, &r.about.Purpose, &r.about.Team, &r.about.Contact, milli{&r.created.At}, &r.created.By, &r.version}
	if k == subscribing {
		s := &r.subscription
		into = append(into, &s.Depends, &s.Queue, &s.Earlier, &s.Courtesy, milli{&s.ReviewBy}, milli{&s.SilencedUntil}, milli{&s.Activity.Seen}, milli{&s.Activity.Fetched},
			milli{&s.Activity.Acknowledged}, milli{&s.Activity.Missed}, &s.Activity.Acknowledgements, &s.Activity.Misses,
			&s.Retention.MinDays, &s.Retention.MaxDays, &s.Retention.AlertAfterDays, milli{&s.Ended})
	} else {
		p := &r.publisher
		into = append(into, &p.ExpectedGapHours, milli{&p.LastPublished}, &p.Messages, &p.Bytes, milli{&p.Ended}, &p.ChannelStage)
	}
	err = rows.Scan(into...)
	r.publisher.ChannelRef, r.subscription.ChannelRef = ch, ch
	return r, err
}

func (k kind) create(ctx context.Context, c *Catalogue, ch model.ChannelRef, what string, r relation) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		channel, err := findChannel(ctx, tx, ch)
		if err != nil {
			return err
		}
		if err := allows(ctx, tx, ch, channel, catalogue.Stage.Publishing); err != nil {
			return err
		}
		id, err := k.insert(ctx, tx, channel, what, r)
		if err != nil {
			return err
		}
		if k == subscribing {
			if r.subscription.Earlier && !r.subscription.Courtesy {
				res, err := tx.ExecContext(ctx, "INSERT INTO deliveries (subscription_id, message_seq) SELECT ?, seq FROM messages WHERE channel_id = ? AND needs_content = 1", id, channel)
				if err != nil {
					return err
				}
				if r.subscription.Backlog.Messages, err = res.RowsAffected(); err != nil {
					return err
				}
			}
			return record(ctx, tx, r.toSubscription().Creation())
		}
		return record(ctx, tx, r.toPublisher().Creation())
	})
}

func (k kind) insert(ctx context.Context, tx *sql.Tx, channel int64, what string, r relation) (int64, error) {
	columns := append(k.columns(), "channel_id", "name", "created_at", "created_by")
	id, err := insert(ctx, tx, string(k)+" "+what,
		fmt.Sprintf("INSERT INTO %ss (%s) VALUES (?%s)", k, strings.Join(columns, ", "), strings.Repeat(", ?", len(columns)-1)),
		append(k.values(r), channel, r.name, r.created.At.UnixMilli(), r.created.By)...)
	if err != nil {
		return 0, err
	}
	return id, k.setAccounts(ctx, tx, id, r.accounts)
}

func (k kind) setAccounts(ctx context.Context, tx *sql.Tx, id int64, accounts []model.AccountRef) error {
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("DELETE FROM %s_accounts WHERE %s_id = ?", k, k), id); err != nil {
		return err
	}
	for _, r := range accounts {
		account, err := findAccount(ctx, tx, r)
		if err != nil {
			return model.AtField("accounts", err)
		}
		if _, err := tx.ExecContext(ctx, fmt.Sprintf("INSERT INTO %s_accounts VALUES (?, ?)", k), id, account); err != nil {
			return err
		}
	}
	return nil
}

func (k kind) update(ctx context.Context, c *Catalogue, ch model.ChannelRef, what string, r relation, by catalogue.Created) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := k.find(ctx, tx, ch, r.name, what)
		if err != nil {
			return err
		}
		if err := k.lasting(ctx, tx, id, what); err != nil {
			return err
		}
		old, err := k.query(ctx, tx, "WHERE x.id = ?", id)
		if err != nil {
			return err
		}
		if k == subscribing {
			if err := r.toSubscription().CanFollow(old[0].toSubscription()); err != nil {
				return err
			}
		}
		if err := update(ctx, tx, string(k)+" "+what, string(k)+"s", strings.Join(k.columns(), " = ?, ")+" = ?", id, r.version, k.values(r)...); err != nil {
			return err
		}
		if err := k.setAccounts(ctx, tx, id, r.accounts); err != nil {
			return err
		}
		channel, err := findChannel(ctx, tx, ch)
		if err != nil {
			return err
		}
		if k == subscribing {
			return changed(ctx, tx, &subject{channel: channel, subscription: id}, r.toSubscription().Change(old[0].toSubscription(), by))
		}
		return changed(ctx, tx, &subject{channel: channel, publisher: id}, r.toPublisher().Change(old[0].toPublisher(), by))
	})
}

func (k kind) find(ctx context.Context, q querier, ch model.ChannelRef, name, what string) (int64, error) {
	channel, err := findChannel(ctx, q, ch)
	if err != nil {
		return 0, err
	}
	return find(ctx, q, label(string(k)+" "+what), fmt.Sprintf("SELECT id FROM %ss WHERE channel_id = ? AND name = ?", k), channel, name)
}

// list returns a channel's relations with names after p.After.
func (k kind) list(ctx context.Context, c *Catalogue, ch model.ChannelRef, p catalogue.Page) ([]relation, error) {
	channel, err := findChannel(ctx, c.read, ch)
	if err != nil {
		return nil, err
	}
	return k.query(ctx, c.read, "WHERE x.channel_id = ? AND x.name > ? ORDER BY x.name LIMIT ?", channel, p.After, p.Limit)
}

func (k kind) get(ctx context.Context, c *Catalogue, ch model.ChannelRef, name, what string) (relation, error) {
	id, err := k.find(ctx, c.read, ch, name, what)
	if err != nil {
		return relation{}, err
	}
	rs, err := k.query(ctx, c.read, "WHERE x.id = ?", id)
	if err != nil {
		return relation{}, err
	}
	return rs[0], nil
}

func (k kind) query(ctx context.Context, q querier, where string, args ...any) ([]relation, error) {
	rs, err := collect(ctx, q, k.scan, k.sel()+where, args...)
	if err != nil {
		return nil, err
	}
	// If somebody changes the accounts between these queries, they come with
	// the older version number. An update based on that is refused, as it
	// should be.
	for i := range rs {
		rs[i].accounts, err = collect(ctx, q, func(rows *sql.Rows) (a model.AccountRef, err error) { return a, rows.Scan(&a.Group, &a.Account) },
			fmt.Sprintf(`SELECT g.name, a.name FROM %s_accounts x JOIN accounts a ON a.id = x.account_id JOIN groups g ON g.id = a.group_id
			             WHERE x.%s_id = ? ORDER BY g.name, a.name`, k, k), rs[i].id)
		if err != nil {
			return nil, err
		}
		if k == subscribing {
			b, err := backlogs(ctx, q, "d.subscription_id = ?", rs[i].id)
			if err != nil {
				return nil, err
			}
			rs[i].subscription.Backlog = b[rs[i].id]
		}
	}
	return rs, nil
}

// backlogs works out what each of some subscriptions is owed. Those that are
// owed nothing are left out.
func backlogs(ctx context.Context, q querier, which string, args ...any) (map[int64]catalogue.Backlog, error) {
	out := map[int64]catalogue.Backlog{}
	_, err := collect(ctx, q, func(rows *sql.Rows) (_ struct{}, err error) {
		var id int64
		var b catalogue.Backlog
		err = rows.Scan(&id, &b.Messages, &b.Bytes, &b.Claimed, milli{&b.Oldest}, milli{&b.Since}, milli{&b.OldestClaim})
		out[id] = b
		return struct{}{}, err
	}, `
		SELECT d.subscription_id, count(*), sum(m.length), sum(d.state = 'claimed'), min(m.published_at),
			min(CASE WHEN d.state = 'pending' THEN coalesce(d.requeued_at, m.published_at) END),
			min(CASE WHEN d.state = 'claimed' THEN (SELECT claimed_at FROM work w
				WHERE w.subscription_id = d.subscription_id AND w.message_seq = d.message_seq AND w.ended_at IS NULL) END)
		FROM deliveries d JOIN messages m ON m.seq = d.message_seq
		WHERE d.settled_at IS NULL AND `+which+" GROUP BY d.subscription_id", args...)
	return out, err
}

func (r relation) toPublisher() catalogue.Publisher {
	p := r.publisher
	p.Publisher, p.About, p.Accounts, p.Created, p.Version = r.name, r.about, r.accounts, r.created, r.version
	return p
}

func fromPublisher(p catalogue.Publisher) relation {
	return relation{name: p.Publisher, about: p.About, accounts: p.Accounts, created: p.Created, version: p.Version, publisher: p}
}

func (r relation) toSubscription() catalogue.Subscription {
	s := r.subscription
	s.Subscription, s.About, s.Accounts, s.Created, s.Version = r.name, r.about, r.accounts, r.created, r.version
	s.ReviewBy = s.ReviewBy.UTC() // it is a date
	return s
}

func fromSubscription(s catalogue.Subscription) relation {
	return relation{name: s.Subscription, about: s.About, accounts: s.Accounts, created: s.Created, version: s.Version, subscription: s}
}

func (c *Catalogue) CreatePublisher(ctx context.Context, p catalogue.Publisher) error {
	if err := p.Check(); err != nil {
		return err
	}
	return publisher.create(ctx, c, p.ChannelRef, p.String(), fromPublisher(p))
}

func (c *Catalogue) GetPublisher(ctx context.Context, p model.PublisherRef) (catalogue.Publisher, error) {
	r, err := publisher.get(ctx, c, p.ChannelRef, p.Publisher, p.String())
	return r.toPublisher(), err
}

func (c *Catalogue) ListPublishers(ctx context.Context, ch model.ChannelRef, p catalogue.Page) (out []catalogue.Publisher, err error) {
	rs, err := publisher.list(ctx, c, ch, p)
	for _, r := range rs {
		out = append(out, r.toPublisher())
	}
	return out, err
}

func (c *Catalogue) UpdatePublisher(ctx context.Context, p catalogue.Publisher, by catalogue.Created) error {
	if err := p.Check(); err != nil {
		return err
	}
	return publisher.update(ctx, c, p.ChannelRef, p.String(), fromPublisher(p), by)
}

func (c *Catalogue) CreateSubscription(ctx context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	return subscribing.create(ctx, c, s.ChannelRef, s.String(), fromSubscription(s))
}

func (c *Catalogue) GetSubscription(ctx context.Context, s model.SubscriptionRef) (catalogue.Subscription, error) {
	r, err := subscribing.get(ctx, c, s.ChannelRef, s.Subscription, s.String())
	return r.toSubscription(), err
}

func subscriptions(rs []relation) (out []catalogue.Subscription) {
	for _, r := range rs {
		out = append(out, r.toSubscription())
	}
	return out
}

func (c *Catalogue) ListSubscriptions(ctx context.Context, ch model.ChannelRef, p catalogue.Page) ([]catalogue.Subscription, error) {
	rs, err := subscribing.list(ctx, c, ch, p)
	return subscriptions(rs), err
}

func (c *Catalogue) ListAccountSubscriptions(ctx context.Context, a model.AccountRef, p catalogue.Page) ([]catalogue.Subscription, error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return nil, err
	}
	rs, err := subscribing.query(ctx, c.read, `
		WHERE x.id IN (SELECT subscription_id FROM subscription_accounts WHERE account_id = ?) AND x.ended_at IS NULL AND g.name || '/' || c.name || '/' || x.name > ?
		ORDER BY g.name || '/' || c.name || '/' || x.name LIMIT ?`, account, p.After, p.Limit)
	return subscriptions(rs), err
}

func (c *Catalogue) UpdateSubscription(ctx context.Context, s catalogue.Subscription, by catalogue.Created) error {
	if err := s.Check(); err != nil {
		return err
	}
	return subscribing.update(ctx, c, s.ChannelRef, s.String(), fromSubscription(s), by)
}
