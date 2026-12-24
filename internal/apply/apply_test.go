package apply

import (
	"bytes"
	"context"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/memory"
	"github.com/TFBW/Panama/internal/client"
	"github.com/TFBW/Panama/internal/content/memstore"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

var ctx = context.Background()

func setup(t *testing.T) (*client.Client, catalogue.Catalogue) {
	cat := memory.New()
	s := &core.Storage{Content: memstore.New(), Catalogue: cat, Settings: core.DefaultSettings, Now: time.Now}
	boss := model.AccountRef{Group: "it", Account: "boss"}
	if err := cat.CreateGroup(ctx, catalogue.Group{Name: "it"}); err != nil {
		t.Fatal(err)
	}
	if err := cat.CreateAccount(ctx, catalogue.Account{AccountRef: boss, Kind: catalogue.Person}); err != nil {
		t.Fatal(err)
	}
	if err := cat.MakeAdministrator(ctx, boss); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.NewSecret(ctx, boss, "x", "x")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&api.Server{Storage: s, Log: slog.New(slog.DiscardHandler)}).Handler(api.Management))
	t.Cleanup(server.Close)
	return &client.Client{URL: server.URL, User: boss.String(), Secret: secret}, cat
}

func example(t *testing.T) string {
	b, err := os.ReadFile("../../examples/frobnicator.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func run(t *testing.T, c *client.Client, text string, dry bool, want Result) string {
	t.Helper()
	var out bytes.Buffer
	got, err := Apply(ctx, c, strings.NewReader(text), dry, &out)
	if err != nil {
		t.Fatalf("Apply: %v\n%s", err, out.String())
	}
	if got != want {
		t.Errorf("result is %+v, want %+v\n%s", got, want, out.String())
	}
	return out.String()
}

func TestApply(t *testing.T) {
	c, cat := setup(t)
	text := example(t)

	// 2 groups, 2 accounts, 1 channel, 1 publisher, 1 subscription; and the
	// administrator's group is not in the file.
	out := run(t, c, text, true, Result{Created: 7, Unlisted: 1})
	if !strings.Contains(out, "would have created channel isp-ops/frobnicator-logs\n") || !strings.Contains(out, "not in the file: group it\n") {
		t.Errorf("a dry run says\n%s", out)
	}
	if gs, _ := cat.ListGroups(ctx, catalogue.Page{Limit: 9}); len(gs) != 1 {
		t.Errorf("a dry run left %d groups", len(gs))
	}
	run(t, c, text, false, Result{Created: 7, Unlisted: 1})
	run(t, c, text, false, Result{Unchanged: 7, Unlisted: 1})

	logs := model.ChannelRef{Group: "isp-ops", Channel: "frobnicator-logs"}
	sub := model.SubscriptionRef{ChannelRef: logs, Subscription: "billing"}
	s, err := cat.GetSubscription(ctx, sub)
	if err != nil || s.Depends != "The monthly invoice run" || len(s.Accounts) != 1 || s.Accounts[0].String() != "billing/loader" || s.Created.By != "it/boss" {
		t.Errorf("subscription is %+v, %v", s, err)
	}

	// Only what the file mentions changes.
	small := `
groups:
  isp-ops:
    accounts:
      site2: {kind: system, title: 2026-01-01}
    channels:
      frobnicator-logs:
        team: Someone Else
        content: null
        publishers:
          sites: {accounts: [isp-ops/site2, isp-ops/site1]}
`
	out = run(t, c, small, true, Result{Created: 1, Changed: 2, Unchanged: 1, Unlisted: 4})
	if !strings.Contains(out, "would have changed channel isp-ops/frobnicator-logs: content, team\n") {
		t.Errorf("a dry run says\n%s", out)
	}
	run(t, c, small, false, Result{Created: 1, Changed: 2, Unchanged: 1, Unlisted: 4})
	out = run(t, c, small, false, Result{Unchanged: 4, Unlisted: 4})
	for _, l := range []string{"group billing", "group it", "account isp-ops/site1", "subscription isp-ops/frobnicator-logs/billing"} {
		if !strings.Contains(out, "not in the file: "+l+"\n") {
			t.Errorf("%s is not mentioned in\n%s", l, out)
		}
	}
	ch, _ := cat.GetChannel(ctx, logs)
	if ch.Team != "Someone Else" || ch.Content != "" || ch.Purpose == "" {
		t.Errorf("channel is %+v", ch)
	}
	if a, _ := cat.GetAccount(ctx, model.AccountRef{Group: "isp-ops", Account: "site2"}); a.Title != "2026-01-01" {
		t.Errorf("a title that looks like a date became %q", a.Title)
	}
}

func TestRefusedBeforeStarting(t *testing.T) {
	c, cat := setup(t)
	for text, want := range map[string]string{
		"":                              "empty",
		"# nothing\n":                   "empty",
		"groups:\n":                     "",
		"groups: {a: &x {title: [*x]}}": "nested too deeply",
		"group: {a: {}}":                `line 1: expected only "groups"`,
		"[]":                            "names and values",
		"groups: {a b: {}}":             "line 1",
		"groups:\n  a: {}\n  a: {}":     "line 3",
		"groups:\n  a:\n    title: x\n    title: y":      "line 4",
		"groups: {a: {name: b}}":                         "already given",
		"groups: {a: {accounts: [x]}}":                   "accounts must contain names",
		"groups: {a: {}}\n---\ngroups: {b: {}}":          "one YAML document",
		"groups: {a: &x {title: y}, b: {<<: *x}}":        "expected a name",
		"groups: {z: {channels: {c: {publishers: hi}}}}": "publishers must contain",
	} {
		_, err := Apply(ctx, c, strings.NewReader(text), false, new(bytes.Buffer))
		if want == "" {
			if err != nil {
				t.Errorf("%q: %v", text, err)
			}
		} else if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want something about %q", text, err, want)
		}
	}
	if gs, _ := cat.ListGroups(ctx, catalogue.Page{Limit: 9}); len(gs) != 1 {
		t.Errorf("there are now %d groups", len(gs))
	}
}

func TestRefusedByServer(t *testing.T) {
	c, _ := setup(t)
	apply := func(text, want string) {
		t.Helper()
		if _, err := Apply(ctx, c, strings.NewReader(text), false, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want something about %q", text, err, want)
		}
	}
	apply("groups:\n  a:\n    accounts:\n      x: {kind: robot}", "line 4: account a/x: ")
	apply("groups:\n  a:\n    colour: red", `"colour" is not something`)
	apply("groups:\n  a:\n    title: 7", "title cannot be a number")
	apply("groups:\n  a:\n    channels:\n      c:\n        team: x", "purpose is required")
	c.Secret = "wrong"
	apply("groups: {a: {}}", "wrong secret")
}

func TestReadIdentity(t *testing.T) {
	path := t.TempDir() + "/x"
	for text, want := range map[string]string{
		client.CurlConfig("a/b", "panama_X"):          "a/b panama_X",
		"# mine\nsilent\nuser: \"a/b:c\"\ncacert = x": "a/b c",
		"user = a/b:c": " ",
		"":             " ",
	} {
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		user, secret, err := client.ReadIdentity(path)
		if user+" "+secret != want || (err == nil) != (want != " ") {
			t.Errorf("%q: %q %q %v", text, user, secret, err)
		}
	}
}
