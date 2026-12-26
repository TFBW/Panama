package apply

import (
	"bytes"
	"context"
	"crypto/x509/pkix"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/memory"
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/certs/certstest"
	"github.com/TFBW/Panama/internal/client"
	"github.com/TFBW/Panama/internal/content/memstore"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

var (
	ctx = context.Background()
	url string // of the latest server
)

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
	if err := cat.MakeAdministrator(ctx, boss, catalogue.By(time.Now())); err != nil {
		t.Fatal(err)
	}
	_, secret, err := s.NewSecret(ctx, boss, "x", "x")
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.crt")
	corp := certstest.New(t, pkix.Name{CommonName: "corp"}, certstest.NewKey(t), nil, certstest.CA)
	if err := os.WriteFile(ca, []byte(corp.PEM()), 0o600); err != nil {
		t.Fatal(err)
	}
	files := &certs.Files{}
	if err := files.AddAuthority("corp", ca, ""); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer((&api.Server{Storage: s, Log: slog.New(slog.DiscardHandler), Authorities: files.Authorities()}).Handler(api.Management, api.NoCertificates))
	t.Cleanup(server.Close)
	url = server.URL
	return connect(t, url, secret), cat
}

// connect makes a client that says it is the administrator.
func connect(t *testing.T, url, secret string) *client.Client {
	path := filepath.Join(t.TempDir(), "x.curlrc")
	if err := os.WriteFile(path, []byte(client.CurlConfig("it/boss", secret)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(url, path)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func example(t *testing.T) string {
	b, err := os.ReadFile("../../examples/frobnicator.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// counts is a Result, without saying what is not in the file.
type counts struct{ Created, Changed, Unchanged, Unlisted int }

func run(t *testing.T, c *client.Client, text string, dry bool, want counts) (string, []Unlisted) {
	t.Helper()
	var out bytes.Buffer
	r, err := Apply(ctx, c, strings.NewReader(text), dry, &out)
	if err != nil {
		t.Fatalf("Apply: %v\n%s", err, out.String())
	}
	if got := (counts{r.Created, r.Changed, r.Unchanged, len(r.Unlisted)}); got != want {
		t.Errorf("result is %+v, want %+v\n%s", got, want, out.String())
	}
	return out.String(), r.Unlisted
}

func TestApply(t *testing.T) {
	c, cat := setup(t)
	text := example(t)

	// 2 groups, 2 accounts, 1 channel, 1 publisher, 1 subscription; and the
	// administrator's group is not in the file.
	out, rest := run(t, c, text, true, counts{Created: 7, Unlisted: 1})
	if !strings.Contains(out, "would have created channel isp-ops/frobnicator-logs\n") || !slices.Equal(rest, []Unlisted{{What: "group it"}}) {
		t.Errorf("a dry run says\n%s and %v", out, rest)
	}
	if gs, _ := cat.ListGroups(ctx, catalogue.Page{Limit: 9}); len(gs) != 1 {
		t.Errorf("a dry run left %d groups", len(gs))
	}
	run(t, c, text, false, counts{Created: 7, Unlisted: 1})
	run(t, c, text, false, counts{Unchanged: 7, Unlisted: 1})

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
	out, _ = run(t, c, small, true, counts{Created: 1, Changed: 2, Unchanged: 1, Unlisted: 4})
	if !strings.Contains(out, "would have changed channel isp-ops/frobnicator-logs: content, team\n") {
		t.Errorf("a dry run says\n%s", out)
	}
	run(t, c, small, false, counts{Created: 1, Changed: 2, Unchanged: 1, Unlisted: 4})
	out, rest = run(t, c, small, false, counts{Unchanged: 4, Unlisted: 4})
	// What was left alone is for the caller to mention, or not.
	if want := []Unlisted{{What: "account isp-ops/site1"}, {What: "group billing"}, {What: "group it"}, {What: "subscription isp-ops/frobnicator-logs/billing"}}; out != "" || !slices.Equal(inOrderOf(rest), want) {
		t.Errorf("it says %q, and that these are not in the file: %v", out, rest)
	}
	ch, _ := cat.GetChannel(ctx, logs)
	if ch.Team != "Someone Else" || ch.Content != "" || ch.Purpose == "" {
		t.Errorf("channel is %+v", ch)
	}
	if a, _ := cat.GetAccount(ctx, model.AccountRef{Group: "isp-ops", Account: "site2"}); a.Title != "2026-01-01" {
		t.Errorf("a title that looks like a date became %q", a.Title)
	}
}

// A backlog is chosen once. Accounts that share a view are pointed out once too.
func TestApplySubscriptions(t *testing.T) {
	c, cat := setup(t)
	file := `
groups:
  a:
    accounts: {one: {kind: system}, two: {kind: system}}
    channels:
      c:
        purpose: P
        team: T
        subscriptions:
          all: {purpose: P, team: T, accounts: [a/one], backlog: true}
          both: {purpose: P, team: T, accounts: [a/one, a/two], backlog: false}
          queue: {purpose: P, team: T, accounts: [a/one, a/two], queue: true}
          look: {purpose: P, team: T, accounts: [a/one, a/two], courtesy: true}
`
	out, _ := run(t, c, file, false, counts{Created: 8, Unlisted: 1})
	const shared = "created subscription a/c/both (its 2 accounts share one view: once one has acknowledged a file, it is gone for the others)\n"
	if !strings.Contains(out, shared) || strings.Count(out, "share") != 1 {
		t.Errorf("it says\n%s", out)
	}
	all := model.SubscriptionRef{ChannelRef: model.ChannelRef{Group: "a", Channel: "c"}, Subscription: "all"}
	if s, err := cat.GetSubscription(ctx, all); err != nil || !s.Earlier {
		t.Errorf("subscription is %+v, %v", s, err)
	}
	if out, _ := run(t, c, file, false, counts{Unchanged: 8, Unlisted: 1}); out != "" {
		t.Errorf("the second time, it says\n%s", out)
	}
	_, err := Apply(ctx, c, strings.NewReader(strings.Replace(file, "backlog: true", "backlog: false", 1)), false, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "line 10: subscription a/c/all") || !strings.Contains(err.Error(), "when it is created") {
		t.Errorf("changing it: %v", err)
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
	c = connect(t, url, "wrong")
	apply("groups: {a: {}}", "wrong secret")
}

func TestApplyCertificates(t *testing.T) {
	c, cat := setup(t)
	key := certstest.NewKey(t)
	pinned := func() string {
		text := certstest.New(t, pkix.Name{CommonName: "x"}, key, nil).PEM()
		return "            " + strings.ReplaceAll(strings.TrimSpace(text), "\n", "\n            ")
	}
	file := `
groups:
  a:
    accounts:
      one:
        kind: system
        certificates:
        - {title: by subject, ca: corp, subject: "CN=one, O=a"}
        - {title: by name, ca: corp, dns_name: One.example}
        - title: pinned
          certificate: |
`
	run(t, c, file+pinned(), true, counts{Created: 5, Unlisted: 1})
	run(t, c, file+pinned(), false, counts{Created: 5, Unlisted: 1})
	run(t, c, file+pinned(), false, counts{Unchanged: 5, Unlisted: 1}) // even though it was renewed
	ks, err := cat.ListCredentials(ctx, model.AccountRef{Group: "a", Account: "one"})
	if err != nil || len(ks) != 3 || ks[0].Certificate.Subject != "CN=one,O=a" || ks[1].Certificate.DNSName != "one.example" || ks[2].Certificate.Pinned == nil {
		t.Errorf("credentials are %+v, %v", ks, err)
	}
	// Three certificates, and the administrator's group. If the file does not
	// mention certificates at all, nobody will think that they are gone.
	for certificates, valid := range map[string]bool{"": false, "certificates: []": true, "certificates: null": true} {
		_, rest := run(t, c, "groups: {a: {accounts: {one: {"+certificates+"}}}}", false, counts{Unchanged: 2, Unlisted: 4})
		if !slices.Contains(rest, Unlisted{`certificate "by name" of account a/one`, valid}) || !slices.Contains(rest, Unlisted{What: "group it"}) {
			t.Errorf("with %q, these are not in the file: %v", certificates, rest)
		}
	}
	// Correcting one adds another.
	_, rest := run(t, c, strings.Replace(file, "O=a", "O=b", 1)+pinned(), true, counts{Created: 1, Unchanged: 4, Unlisted: 2})
	if !slices.Contains(rest, Unlisted{`certificate "by subject" of account a/one`, true}) {
		t.Errorf("after a correction, these are not in the file: %v", rest)
	}
	for text, want := range map[string]string{
		"groups: {a: {accounts: {one: {certificates: {x: y}}}}}":                                                      "must be a list",
		"groups: {a: {accounts: {one: {certificates: [x]}}}}":                                                         "names and values",
		"groups: {a: {accounts: {one: {certificates: [{type: secret}]}}}}":                                            "do not give a type",
		"groups: {a: {accounts: {one: {certificates: [{title: t, ca: x, subject: CN=y}]}}}}":                          `no CA called "x"`,
		"groups: {a: {accounts: {two: {kind: system, certificates: [{title: t, ca: corp, dns_name: one.example}]}}}}": "already",
	} {
		if _, err := Apply(ctx, c, strings.NewReader(text), false, new(bytes.Buffer)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want something about %q", text, err, want)
		}
	}
}

// Settings that have parts, or defaults that are not empty, must not look
// changed for ever.
func TestApplyRetention(t *testing.T) {
	c, cat := setup(t)
	head := "groups:\n  ops:\n    channels:\n      c: {purpose: P, team: T"
	logs := model.ChannelRef{Group: "ops", Channel: "c"}
	two, sixty := 2.0, 60
	for i, step := range []struct {
		text string
		want catalogue.Retention
	}{
		{", retention: {min_days: 30, max_days: 60}", catalogue.Retention{MinDays: 30, MaxDays: &sixty}},
		{", retention: {alert_after_days: 2}", catalogue.Retention{MinDays: 30, MaxDays: &sixty, AlertAfterDays: &two}},
		{", retention: {min_days: null, max_days: null}", catalogue.Retention{MinDays: 14, AlertAfterDays: &two}},
		{", retention: null", catalogue.DefaultRetention},
	} {
		first := counts{Changed: 1, Unchanged: 1, Unlisted: 1}
		if i == 0 {
			first = counts{Created: 2, Unlisted: 1}
		}
		run(t, c, head+step.text+"}\n", false, first)
		run(t, c, head+step.text+"}\n", false, counts{Unchanged: 2, Unlisted: 1})
		if ch, err := cat.GetChannel(ctx, logs); err != nil || !reflect.DeepEqual(ch.Retention, step.want) {
			t.Errorf("%s: %+v, %v", step.text, ch.Retention, err)
		}
	}
}

func TestApplyToWhatHasEnded(t *testing.T) {
	c, cat := setup(t)
	text := example(t)
	run(t, c, text, false, counts{Created: 7, Unlisted: 1})
	sub := model.SubscriptionRef{ChannelRef: model.ChannelRef{Group: "isp-ops", Channel: "frobnicator-logs"}, Subscription: "billing"}
	why := catalogue.Note{At: time.Now(), Author: "it/boss", Text: "Over"}
	if err := cat.EndSubscription(ctx, model.AccountRef{Group: "billing", Account: "loader"}, sub, why); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if _, err := Apply(ctx, c, strings.NewReader(text), false, &out); err == nil || !strings.Contains(err.Error(), "subscription isp-ops/frobnicator-logs/billing: it ended at") {
		t.Errorf("Apply = %v", err)
	}
	// Without it, all is well, and there is nothing to report.
	i := strings.Index(text, "        subscriptions:\n")
	j := strings.Index(text, "  billing:\n    title:")
	run(t, c, text[:i]+text[j:], false, counts{Unchanged: 6, Unlisted: 1})
}

func TestApplyStage(t *testing.T) {
	c, cat := setup(t)
	head := "groups:\n  ops:\n    channels:\n      c: {purpose: P, team: T"
	run(t, c, head+", stage: closed, notice: Bye}\n", false, counts{Created: 2, Unlisted: 1})
	run(t, c, head+", stage: null, notice: null}\n", false, counts{Changed: 1, Unchanged: 1, Unlisted: 1})
	run(t, c, head+", stage: null, notice: null}\n", false, counts{Unchanged: 2, Unlisted: 1})
	if ch, err := cat.GetChannel(ctx, model.ChannelRef{Group: "ops", Channel: "c"}); err != nil || ch.Stage != catalogue.Active || ch.Notice != "" {
		t.Errorf("%+v, %v", ch, err)
	}
}

func inOrderOf(us []Unlisted) []Unlisted {
	return slices.SortedFunc(slices.Values(us), func(a, b Unlisted) int { return strings.Compare(a.What, b.What) })
}
