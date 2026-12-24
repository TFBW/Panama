package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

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
		_, err := insert(ctx, tx, "group "+g.Name,
			"INSERT INTO groups (name, title, team, contact, created_at, created_by) VALUES (?, ?, ?, ?, ?, ?)",
			g.Name, g.Title, g.Team, g.Contact, g.Created.At.UnixMilli(), g.Created.By)
		return err
	})
}

func (c *Catalogue) GetGroup(ctx context.Context, name string) (catalogue.Group, error) {
	return one(ctx, c.read, "group "+name, scanGroup, selectGroup+"WHERE name = ?", name)
}

func (c *Catalogue) ListGroups(ctx context.Context, p catalogue.Page) ([]catalogue.Group, error) {
	return collect(ctx, c.read, scanGroup, selectGroup+"WHERE name > ? ORDER BY name LIMIT ?", p.After, p.Limit)
}

func (c *Catalogue) UpdateGroup(ctx context.Context, g catalogue.Group) error {
	if err := g.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findGroup(ctx, tx, g.Name)
		if err != nil {
			return err
		}
		return update(ctx, tx, "group "+g.Name, "groups", "title = ?, team = ?, contact = ?", id, g.Version, g.Title, g.Team, g.Contact)
	})
}

// Accounts

const selectAccount = `
	SELECT g.name, a.name, a.title, a.kind, a.team, a.contact, a.staging_quota, a.disabled, a.administrator, a.created_at, a.created_by, a.version
	FROM accounts a JOIN groups g ON g.id = a.group_id `

func scanAccount(rows *sql.Rows) (a catalogue.Account, err error) {
	var at int64
	err = rows.Scan(&a.Group, &a.Account, &a.Title, &a.Kind, &a.Team, &a.Contact, &a.StagingQuota, &a.Disabled, &a.Administrator, &at, &a.Created.By, &a.Version)
	a.Created.At = time.UnixMilli(at)
	return a, err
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
			`INSERT INTO accounts (group_id, name, title, kind, team, contact, staging_quota, disabled, created_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			group, a.Account, a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, a.Disabled, a.Created.At.UnixMilli(), a.Created.By)
		return err
	})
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

func (c *Catalogue) UpdateAccount(ctx context.Context, a catalogue.Account) error {
	if err := a.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findAccount(ctx, tx, a.AccountRef)
		if err != nil {
			return err
		}
		if err := update(ctx, tx, "account "+a.String(), "accounts", "title = ?, kind = ?, team = ?, contact = ?, staging_quota = ?, disabled = ?",
			id, a.Version, a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, a.Disabled); err != nil {
			return err
		}
		var last bool
		err = tx.QueryRowContext(ctx, `
			SELECT administrator AND disabled AND NOT EXISTS (SELECT 1 FROM accounts WHERE administrator AND NOT disabled)
			FROM accounts WHERE id = ?`, id).Scan(&last)
		if err == nil && last {
			err = model.ErrLastAdministrator
		}
		return err
	})
}

func (c *Catalogue) MakeAdministrator(ctx context.Context, r model.AccountRef) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findAccount(ctx, tx, r)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE accounts SET administrator = 1, version = version + 1 WHERE id = ? AND administrator = 0", id)
		return err
	})
}

func (c *Catalogue) Roles(ctx context.Context, r model.AccountRef) ([]catalogue.Role, error) {
	id, err := findAccount(ctx, c.read, r)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (r catalogue.Role, err error) { return r, rows.Scan(&r.Role, &r.On) }, `
		SELECT DISTINCT 'publisher', g.name || '/' || c.name
		FROM publisher_accounts x JOIN publishers p ON p.id = x.publisher_id JOIN channels c ON c.id = p.channel_id JOIN groups g ON g.id = c.group_id
		WHERE x.account_id = ?1
		UNION ALL
		SELECT 'subscriber', g.name || '/' || c.name || '/' || s.name
		FROM subscription_accounts x JOIN subscriptions s ON s.id = x.subscription_id JOIN channels c ON c.id = s.channel_id JOIN groups g ON g.id = c.group_id
		WHERE x.account_id = ?1
		ORDER BY 1, 2`, id)
}

// Secrets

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

func (c *Catalogue) ListSecrets(ctx context.Context, r model.AccountRef) ([]catalogue.Secret, error) {
	account, err := findAccount(ctx, c.read, r)
	if err != nil {
		return nil, err
	}
	return collect(ctx, c.read, func(rows *sql.Rows) (catalogue.Secret, error) {
		s := catalogue.Secret{Account: r}
		var hash []byte
		var at int64
		err := rows.Scan(&s.ID, &s.Title, &hash, &at, &s.Created.By)
		copy(s.Hash[:], hash)
		s.Created.At = time.UnixMilli(at)
		return s, err
	}, "SELECT id, title, hash, created_at, created_by FROM secrets WHERE account_id = ? ORDER BY created_at, id", account)
}

func (c *Catalogue) RevokeSecret(ctx context.Context, r model.AccountRef, id string) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		account, err := findAccount(ctx, tx, r)
		if err != nil {
			return err
		}
		res, err := tx.ExecContext(ctx, "DELETE FROM secrets WHERE account_id = ? AND id = ?", account, id)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			return fmt.Errorf("%w: secret %s", model.ErrNotFound, id)
		}
		return nil
	})
}

func (c *Catalogue) Authenticate(ctx context.Context, r model.AccountRef, hash [32]byte) (catalogue.Account, error) {
	a, err := one(ctx, c.read, "", scanAccount, selectAccount+`
		WHERE g.name = ? AND a.name = ? AND a.disabled = 0 AND EXISTS (SELECT 1 FROM secrets WHERE account_id = a.id AND hash = ?)`,
		r.Group, r.Account, hash[:])
	if errors.Is(err, model.ErrNotFound) {
		err = model.ErrBadSecret
	}
	return a, err
}

func (c *Catalogue) IsPublisher(ctx context.Context, a model.AccountRef) (ok bool, err error) {
	account, err := findAccount(ctx, c.read, a)
	if err != nil {
		return false, err
	}
	err = c.read.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM publisher_accounts WHERE account_id = ?)", account).Scan(&ok)
	return ok, err
}

// Channels

const selectChannel = `
	SELECT g.name, c.name, c.title, c.purpose, c.team, c.contact, c.content, c.created_at, c.created_by, c.version,
		(SELECT count(*) FROM subscriptions WHERE channel_id = c.id)
	FROM channels c JOIN groups g ON g.id = c.group_id `

func scanChannel(rows *sql.Rows) (c catalogue.Channel, err error) {
	var at int64
	err = rows.Scan(&c.Group, &c.Channel, &c.Title, &c.Purpose, &c.Team, &c.Contact, &c.Content, &at, &c.Created.By, &c.Version, &c.Readers)
	c.Created.At = time.UnixMilli(at)
	return c, err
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
			`INSERT INTO channels (group_id, name, title, purpose, team, contact, content, created_at, created_by)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			group, ch.Channel, ch.Title, ch.Purpose, ch.Team, ch.Contact, ch.Content, ch.Created.At.UnixMilli(), ch.Created.By)
		return err
	})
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

func (c *Catalogue) UpdateChannel(ctx context.Context, ch catalogue.Channel) error {
	if err := ch.Check(); err != nil {
		return err
	}
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := findChannel(ctx, tx, ch.ChannelRef)
		if err != nil {
			return err
		}
		return update(ctx, tx, "channel "+ch.String(), "channels", "title = ?, purpose = ?, team = ?, contact = ?, content = ?",
			id, ch.Version, ch.Title, ch.Purpose, ch.Team, ch.Contact, ch.Content)
	})
}

// Publishers and subscriptions, which are much alike

type relation struct {
	id       int64
	name     string
	about    catalogue.About
	depends  string // for subscriptions only
	queue    bool   // the same
	accounts []model.AccountRef
	created  catalogue.Created
	version  int64
}

// kind is a kind of relation. It names the tables.
type kind string

const (
	publisher   kind = "publisher"
	subscribing kind = "subscription"
)

func (k kind) columns() []string {
	if k == subscribing {
		return []string{"title", "purpose", "team", "contact", "depends", "queue"}
	}
	return []string{"title", "purpose", "team", "contact"}
}

func (k kind) values(r relation) []any {
	v := []any{r.about.Title, r.about.Purpose, r.about.Team, r.about.Contact}
	if k == subscribing {
		v = append(v, r.depends, r.queue)
	}
	return v
}

func (k kind) create(ctx context.Context, c *Catalogue, ch model.ChannelRef, what string, r relation) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		channel, err := findChannel(ctx, tx, ch)
		if err != nil {
			return err
		}
		columns := append(k.columns(), "channel_id", "name", "created_at", "created_by")
		id, err := insert(ctx, tx, string(k)+" "+what,
			fmt.Sprintf("INSERT INTO %ss (%s) VALUES (?%s)", k, strings.Join(columns, ", "), strings.Repeat(", ?", len(columns)-1)),
			append(k.values(r), channel, r.name, r.created.At.UnixMilli(), r.created.By)...)
		if err != nil {
			return err
		}
		return k.setAccounts(ctx, tx, id, r.accounts)
	})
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

func (k kind) update(ctx context.Context, c *Catalogue, ch model.ChannelRef, what string, r relation) error {
	return c.change(ctx, func(tx *sql.Tx) error {
		id, err := k.find(ctx, tx, ch, r.name, what)
		if err != nil {
			return err
		}
		if err := update(ctx, tx, string(k)+" "+what, string(k)+"s", strings.Join(k.columns(), " = ?, ")+" = ?", id, r.version, k.values(r)...); err != nil {
			return err
		}
		return k.setAccounts(ctx, tx, id, r.accounts)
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
	return k.query(ctx, c, "WHERE channel_id = ? AND name > ? ORDER BY name LIMIT ?", channel, p.After, p.Limit)
}

func (k kind) get(ctx context.Context, c *Catalogue, ch model.ChannelRef, name, what string) (relation, error) {
	id, err := k.find(ctx, c.read, ch, name, what)
	if err != nil {
		return relation{}, err
	}
	rs, err := k.query(ctx, c, "WHERE id = ?", id)
	if err != nil {
		return relation{}, err
	}
	return rs[0], nil
}

func (k kind) query(ctx context.Context, c *Catalogue, where string, args ...any) ([]relation, error) {
	extra := "'', 0"
	if k == subscribing {
		extra = "depends, queue"
	}
	rs, err := collect(ctx, c.read, func(rows *sql.Rows) (r relation, err error) {
		var at int64
		err = rows.Scan(&r.id, &r.name, &r.about.Title, &r.about.Purpose, &r.about.Team, &r.about.Contact, &r.depends, &r.queue, &at, &r.created.By, &r.version)
		r.created.At = time.UnixMilli(at)
		return r, err
	}, fmt.Sprintf("SELECT id, name, title, purpose, team, contact, %s, created_at, created_by, version FROM %ss %s", extra, k, where), args...)
	if err != nil {
		return nil, err
	}
	// If somebody changes the accounts between these queries, they come with
	// the older version number. An update based on that is refused, as it
	// should be.
	for i := range rs {
		rs[i].accounts, err = collect(ctx, c.read, func(rows *sql.Rows) (a model.AccountRef, err error) { return a, rows.Scan(&a.Group, &a.Account) },
			fmt.Sprintf(`SELECT g.name, a.name FROM %s_accounts x JOIN accounts a ON a.id = x.account_id JOIN groups g ON g.id = a.group_id
			             WHERE x.%s_id = ? ORDER BY g.name, a.name`, k, k), rs[i].id)
		if err != nil {
			return nil, err
		}
	}
	return rs, nil
}

func (r relation) publisher(ch model.ChannelRef) catalogue.Publisher {
	return catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: ch, Publisher: r.name},
		About: r.about, Accounts: r.accounts, Created: r.created, Version: r.version}
}

func (c *Catalogue) CreatePublisher(ctx context.Context, p catalogue.Publisher) error {
	if err := p.Check(); err != nil {
		return err
	}
	return publisher.create(ctx, c, p.ChannelRef, p.String(), relation{name: p.Publisher, about: p.About, accounts: p.Accounts, created: p.Created})
}

func (c *Catalogue) GetPublisher(ctx context.Context, p model.PublisherRef) (catalogue.Publisher, error) {
	r, err := publisher.get(ctx, c, p.ChannelRef, p.Publisher, p.String())
	return r.publisher(p.ChannelRef), err
}

func (c *Catalogue) ListPublishers(ctx context.Context, ch model.ChannelRef, p catalogue.Page) (out []catalogue.Publisher, err error) {
	rs, err := publisher.list(ctx, c, ch, p)
	for _, r := range rs {
		out = append(out, r.publisher(ch))
	}
	return out, err
}

func (c *Catalogue) UpdatePublisher(ctx context.Context, p catalogue.Publisher) error {
	if err := p.Check(); err != nil {
		return err
	}
	return publisher.update(ctx, c, p.ChannelRef, p.String(), relation{name: p.Publisher, about: p.About, accounts: p.Accounts, version: p.Version})
}

func (c *Catalogue) subscription(ctx context.Context, r relation, ch model.ChannelRef) (catalogue.Subscription, error) {
	s := catalogue.Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: ch, Subscription: r.name},
		About: r.about, Depends: r.depends, Queue: r.queue, Accounts: r.accounts, Created: r.created, Version: r.version}
	var oldest sql.NullInt64
	err := c.read.QueryRowContext(ctx, `
		SELECT count(*), coalesce(sum(m.length), 0), coalesce(sum(d.state = 'claimed'), 0), min(m.published_at) FROM deliveries d JOIN messages m ON m.seq = d.message_seq
		WHERE d.subscription_id = ? AND d.state IN ('pending', 'claimed')`, r.id).Scan(&s.Backlog.Messages, &s.Backlog.Bytes, &s.Backlog.Claimed, &oldest)
	if oldest.Valid {
		s.Backlog.Oldest = time.UnixMilli(oldest.Int64)
	}
	return s, err
}

func (c *Catalogue) CreateSubscription(ctx context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	return subscribing.create(ctx, c, s.ChannelRef, s.String(), relation{name: s.Subscription, about: s.About, depends: s.Depends, queue: s.Queue, accounts: s.Accounts, created: s.Created})
}

func (c *Catalogue) GetSubscription(ctx context.Context, s model.SubscriptionRef) (catalogue.Subscription, error) {
	r, err := subscribing.get(ctx, c, s.ChannelRef, s.Subscription, s.String())
	if err != nil {
		return catalogue.Subscription{}, err
	}
	return c.subscription(ctx, r, s.ChannelRef)
}

func (c *Catalogue) ListSubscriptions(ctx context.Context, ch model.ChannelRef, p catalogue.Page) (out []catalogue.Subscription, err error) {
	rs, err := subscribing.list(ctx, c, ch, p)
	if err != nil {
		return nil, err
	}
	for _, r := range rs {
		s, err := c.subscription(ctx, r, ch)
		if err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}

func (c *Catalogue) UpdateSubscription(ctx context.Context, s catalogue.Subscription) error {
	if err := s.Check(); err != nil {
		return err
	}
	return subscribing.update(ctx, c, s.ChannelRef, s.String(), relation{name: s.Subscription, about: s.About, depends: s.Depends, queue: s.Queue, accounts: s.Accounts, version: s.Version})
}
