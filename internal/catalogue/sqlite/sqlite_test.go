package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/cataloguetest"
	"github.com/TFBW/Panama/internal/model"
)

var ctx = context.Background()

func open(t *testing.T, path string) *Catalogue {
	t.Helper()
	c, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestCatalogue(t *testing.T) {
	cataloguetest.Run(t, func(t *testing.T) catalogue.Catalogue {
		c := open(t, filepath.Join(t.TempDir(), "odd +&name?#%20.db"))
		t.Cleanup(func() { checkDatabase(t, c) })
		return c
	})
}

// checkDatabase looks for damage and for broken references.
func checkDatabase(t *testing.T, c *Catalogue) {
	t.Helper()
	var result string
	if err := c.write.QueryRow("PRAGMA integrity_check").Scan(&result); err != nil || result != "ok" {
		t.Errorf("integrity_check: %s, %v", result, err)
	}
	rows, err := c.write.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Error(err)
		return
	}
	defer rows.Close()
	if rows.Next() {
		t.Error("foreign_key_check found broken references")
	}
}

// The promises about durability rest on these settings.
func TestSettings(t *testing.T) {
	c := open(t, filepath.Join(t.TempDir(), "x.db"))
	for name, db := range map[string]*sql.DB{"read": c.read, "write": c.write} {
		for pragma, want := range map[string]string{"journal_mode": "wal", "synchronous": "2", "foreign_keys": "1"} {
			var got string
			if err := db.QueryRow("PRAGMA " + pragma).Scan(&got); err != nil || got != want {
				t.Errorf("%s: %s is %s, %v; want %s", name, pragma, got, err, want)
			}
		}
	}
	if _, err := c.read.Exec("DELETE FROM groups"); err == nil {
		t.Error("the connections for reading can write")
	}
}

func TestReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	c := open(t, path)
	if err := c.CreateGroup(ctx, catalogue.Group{Name: "g"}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := findGroup(ctx, open(t, path).read, "g"); err != nil {
		t.Error(err)
	}
	for _, p := range []string{path, path + "-wal"} {
		if info, err := os.Stat(p); err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v; want it readable only by its owner", p, info, err)
		}
	}
}

func TestPrototypeDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	c := open(t, path)
	if _, err := c.write.Exec("PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "early prototype") {
		t.Errorf("Open = %v", err)
	}
}

// A database from any version since the baseline is brought up to date, and keeps
// what is in it.
func TestOlderDatabaseIsUpdated(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	db, err := sql.Open("sqlite3", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{migrations[0], fmt.Sprintf("PRAGMA user_version = %d", baseline),
		"INSERT INTO groups VALUES (1, 'g', '', '', '', 1, 'x/y', 1)",
		"INSERT INTO accounts (group_id, name, title, kind, team, contact, disabled, created_at, created_by) VALUES (1, 'a', 'T', 'system', '', '', 0, 1, 'x/y')",
		"INSERT INTO channels VALUES (1, 1, 'c', '', 'P', 'T', '', '', 1, NULL, NULL, 'active', '', 0, 0, '', '', 0, 'UTC', 0, NULL, 1, 'x/y', 1)",
		"INSERT INTO subscriptions (channel_id, name, title, purpose, team, contact, depends, queue, created_at, created_by) VALUES (1, 's', '', 'P', 'T', '', '', 0, 1, 'x/y')"} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	for range 2 { // the second time, there is nothing left to do
		c := open(t, path)
		a, err := c.GetAccount(ctx, model.AccountRef{Group: "g", Account: "a"})
		if err != nil || a.Title != "T" || a.BelievedFrom != nil {
			t.Errorf("%+v, %v", a, err)
		}
		s, err := c.GetSubscription(ctx, model.SubscriptionRef{ChannelRef: model.ChannelRef{Group: "g", Channel: "c"}, Subscription: "s"})
		if err != nil || s.Purpose != "P" || s.Earlier {
			t.Errorf("%+v, %v", s, err)
		}
		c.Close()
	}
}

func TestNewerDatabaseIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.db")
	c := open(t, path)
	if _, err := c.write.Exec("PRAGMA user_version = 999"); err != nil {
		t.Fatal(err)
	}
	c.Close()
	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Errorf("Open = %v", err)
	}
}

// These run often, on tables that grow without limit, so none may read a whole
// table.
func TestQueriesUseIndexes(t *testing.T) {
	c := open(t, filepath.Join(t.TempDir(), "x.db"))
	for _, q := range []string{
		"SELECT 1 FROM messages WHERE fingerprint = 'x' AND account_id = 1 AND uploaded = 1",
		"SELECT 1 FROM messages WHERE staging_id = 1",
		"SELECT m.seq FROM messages m JOIN deliveries d ON d.message_seq = m.seq WHERE m.id = 'x' AND d.subscription_id = 1",
		"SELECT * FROM deliveries d JOIN messages m ON m.seq = d.message_seq WHERE d.subscription_id = 1 AND d.state = 'pending' ORDER BY d.message_seq LIMIT 10",
		"SELECT 1 FROM staging WHERE fingerprint = 'x' AND published = 0",
		"DELETE FROM staging WHERE expires_at <= 1",
	} {
		rows, err := c.write.Query("EXPLAIN QUERY PLAN " + q)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var a, b, n int
			var detail string
			if err := rows.Scan(&a, &b, &n, &detail); err != nil {
				t.Fatal(err)
			}
			if strings.HasPrefix(detail, "SCAN") || strings.Contains(detail, "TEMP B-TREE") {
				t.Errorf("%s\n\t%s", q, detail)
			}
		}
		rows.Close()
	}
}
