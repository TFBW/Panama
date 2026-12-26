package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

const admin = "it/admin"

// withAdmin adds an administrator to the usual accounts.
func withAdmin(t *testing.T) *fixture {
	f := newFixture(t)
	c := f.storage.Catalogue
	f.must(c.CreateGroup(ctx, catalogue.Group{Name: "it"}))
	f.must(c.CreateAccount(ctx, catalogue.Account{Kind: catalogue.Person, AccountRef: account(admin)}))
	f.must(c.MakeAdministrator(ctx, account(admin), catalogue.By(time.Now())))
	_, secret, err := f.storage.NewSecret(ctx, account(admin), "x", "test")
	f.must(err)
	f.secrets[admin] = secret
	return f
}

func (f *fixture) must(err error) {
	f.Helper()
	if err != nil {
		f.Fatal(err)
	}
}

func (f *fixture) post(as, path, body string) response {
	f.Helper()
	return f.do(as, "POST", path, []byte(body), header("Content-Type", "application/json"))
}

func (f *fixture) patch(as, path, etag, body string) response {
	f.Helper()
	return f.do(as, "PATCH", path, []byte(body), header("Content-Type", "application/merge-patch+json"), header("If-Match", etag))
}

// has checks that a JSON object includes everything in another.
func (f *fixture) has(what string, r response, want string) {
	f.Helper()
	var got, w map[string]any
	if err := json.Unmarshal([]byte(r.text), &got); err != nil {
		f.Errorf("%s: %q: %v", what, r.text, err)
		return
	}
	f.must(json.Unmarshal([]byte(want), &w))
	for k, v := range w {
		if g, ok := got[k]; !ok || fmt.Sprintf("%#v", g) != fmt.Sprintf("%#v", v) {
			f.Errorf("%s: %s is %#v, want %#v", what, k, g, v)
		}
	}
}

func TestManageEverything(t *testing.T) {
	f := withAdmin(t)
	about := `"title":"T","purpose":"P","team":"Tm","contact":"C"`
	for _, c := range []struct{ list, item, in, extra, patch, patched string }{
		{"/v1/-/groups", "/v1/new/-", `{"name":"new","title":"T","team":"Tm","contact":"C"}`, `{"created_by":"it/admin"}`,
			`{"title":"T2","team":null}`, `{"name":"new","title":"T2","team":"","contact":"C"}`},
		{"/v1/new/-/accounts", "/v1/new/-/accounts/a", `{"name":"a","title":"T","kind":"person","team":"Tm","contact":"C","staging_quota_bytes":5,"disabled":false}`,
			`{"group":"new","administrator":false,"created_by":"it/admin"}`, `{"kind":"system","staging_quota_bytes":null,"disabled":true}`,
			`{"name":"a","title":"T","kind":"system","staging_quota_bytes":null,"disabled":true}`},
		{"/v1/new/-/channels", "/v1/new/c", `{"name":"c",` + about + `,"content":"CSV","retention":{"min_days":30}}`, `{"group":"new","readers":0,"retention":{"min_days":30,"max_days":null,"alert_after_days":null}}`,
			`{"content":"XML","retention":{"alert_after_days":2.5}}`, `{"content":"XML","purpose":"P","retention":{"min_days":30,"max_days":null,"alert_after_days":2.5}}`},
		{"/v1/new/c/publishers", "/v1/new/c/publishers/p", `{"name":"p",` + about + `,"accounts":["isp/site","new/a"],"expected_gap_hours":0.5}`, `{"created_by":"it/admin","overdue":false,"last_published":null}`,
			`{"accounts":["isp/colleague"],"name":"p","expected_gap_hours":null}`, `{"accounts":["isp/colleague"],"team":"Tm","expected_gap_hours":null}`},
		{"/v1/new/c/subscriptions", "/v1/new/c/subscriptions/s", `{"name":"s",` + about + `,"depends":"D","accounts":["billing/reader"],"review_by":"2030-02-28"}`,
			`{"channel":"new/c","queue":false,"claimed_messages":0,"pending_messages":0,"pending_bytes":0,"oldest_pending":null}`, `{"depends":"","queue":true,"review_by":null}`, `{"depends":"","queue":true,"accounts":["billing/reader"],"review_by":null}`},
	} {
		f.want("not yet there", f.do(admin, "GET", c.item, nil), 404, "not found")
		made := f.want("create "+c.item, f.post(admin, c.list, c.in), 201, "{")
		if !strings.Contains(c.in, `"retention"`) { // which comes back with the rest of it
			f.has("created "+c.item, made, c.in)
		}
		f.has("created "+c.item, made, c.extra)
		f.want("create again", f.post(admin, c.list, c.in), 409, "exists")

		got := f.want("get", f.do(admin, "GET", c.item, nil), 200, made.text)
		etag := got.Header.Get("ETag")
		if etag == "" || etag != made.Header.Get("ETag") {
			t.Errorf("%s: ETags are %q and %q", c.item, made.Header.Get("ETag"), etag)
		}
		f.want("list", f.do(admin, "GET", c.list, nil), 200, strings.TrimSpace(made.text))

		f.want("change without a version", f.do(admin, "PATCH", c.item, []byte(c.patch), header("Content-Type", "application/merge-patch+json")), 428, "If-Match")
		f.want("change the wrong version", f.patch(admin, c.item, `"99"`, c.patch), 412, "changed")
		f.want("rename", f.patch(admin, c.item, etag, `{"name":"other"}`), 422, "cannot be changed")
		f.want("unknown field", f.patch(admin, c.item, etag, `{"created_by":"me"}`), 422, `"created_by"`)
		f.want("wrong type", f.patch(admin, c.item, etag, `{"title":7}`), 422, "title")
		changed := f.want("change", f.patch(admin, c.item, etag, c.patch), 200, "{")
		f.has("changed "+c.item, changed, c.patched)
		f.want("change again", f.patch(admin, c.item, etag, c.patch), 412, "changed")
		f.want("get changed", f.do(admin, "GET", c.item, nil), 200, changed.text)
	}
	// It all works together: the publisher that was put on the record can send.
	data := []byte("x")
	f.want("enable", f.patch(admin, "/v1/new/-/accounts/a", `"2"`, `{"disabled":false}`), 200, "")
	f.stage("isp/colleague", data, "f")
	f.want("publish", f.do("isp/colleague", "POST", staging(data)+"/publish?channel=new/c", nil), 201, "new/c")
	f.has("backlog", f.do(admin, "GET", "/v1/new/c/subscriptions/s", nil), `{"pending_messages":1,"pending_bytes":1}`)
	f.has("readers", f.do(admin, "GET", "/v1/new/c", nil), `{"readers":1}`)
}

func TestOnlyAdministratorsManage(t *testing.T) {
	f := withAdmin(t)
	about := `"purpose":"P","team":"T"`
	for _, c := range [][3]string{
		{"POST", "/v1/-/groups", `{"name":"x"}`},
		{"POST", "/v1/isp/-/accounts", `{"name":"x","kind":"person"}`},
		{"POST", "/v1/isp/-/channels", `{"name":"x",` + about + `}`},
		{"POST", "/v1/isp/logs/publishers", `{"name":"x",` + about + `,"accounts":["isp/site"]}`},
		{"POST", "/v1/isp/logs/subscriptions", `{"name":"x",` + about + `,"accounts":["isp/site"]}`},
		{"POST", "/v1/it/-/accounts/admin/credentials", `{"type":"secret","title":"x"}`},
		{"PATCH", "/v1/isp/-", `{}`},
		{"PATCH", "/v1/isp/-/accounts/site", `{}`},
		{"PATCH", "/v1/isp/logs", `{}`},
		{"PATCH", "/v1/isp/logs/publishers/sites", `{}`},
		{"PATCH", "/v1/isp/logs/subscriptions/archive", `{}`},
		{"GET", "/v1/isp/-/accounts", ""},
		{"GET", "/v1/isp/-/accounts/site", ""},
		{"GET", "/v1/it/-/accounts/admin/credentials", ""},
		{"DELETE", "/v1/it/-/accounts/admin/credentials/x", ""},
		{"POST", "/v1/isp/logs/subscriptions/archive/silence", `{"until":null,"note":"x"}`},
	} {
		types := map[string]string{"PATCH": "application/merge-patch+json", "POST": "application/json"}
		send := func(as string) response {
			return f.do(as, c[0], c[1], []byte(c[2]), header("Content-Type", types[c[0]]), header("If-Match", `"1"`))
		}
		f.want(c[0]+" "+c[1]+" as anyone", send(site), 403, "administrator")
		f.want(c[0]+" "+c[1]+" as nobody", send(""), 401, "")
		if r := send(admin); r.StatusCode == 403 || r.StatusCode == 401 {
			t.Errorf("%s %s as an administrator: %d %q", c[0], c[1], r.StatusCode, r.text)
		}
	}
	// Every relation is there for all to see.
	for _, p := range []string{"/v1/-/groups", "/v1/isp/-", "/v1/isp/-/channels", "/v1/isp/logs", "/v1/isp/logs/publishers", "/v1/isp/logs/publishers/sites",
		"/v1/isp/logs/subscriptions", "/v1/isp/logs/subscriptions/archive", "/v1/isp/logs/impact", "/v1/isp/logs/notes",
		"/v1/isp/logs/publishers/sites/notes", "/v1/isp/logs/subscriptions/archive/notes", "/v1/isp/logs/subscriptions/archive/follow-up"} {
		f.want(p, f.do(site, "GET", p, nil), 200, "{")
	}
}

func TestRefusedRecords(t *testing.T) {
	f := withAdmin(t)
	for _, c := range []struct {
		body   string
		status int
		text   string
	}{
		{`{"name":"x","purpose":"P"}`, 422, `"field":"team"`},
		{`{"name":"x","purpose":" ","team":"T"}`, 422, `"field":"purpose"`},
		{`{"name":"a b","purpose":"P","team":"T"}`, 422, `"field":"name"`},
		{`{"purpose":"P","team":"T"}`, 422, `"field":"name"`},
		{`{"name":"x","Purpose":"P","team":"T"}`, 422, `"field":"Purpose"`},
		{`{"name":"x","purpose":"P","team":["T"]}`, 422, `"field":"team"`},
		{`{"name":"x","purpose":"P","team":"T","public":true}`, 422, `"field":"public"`},
		{`{"name":"x","purpose":"P","team":"T","naming":{"pattern":"("}}`, 422, `"field":"naming.pattern"`},
		{`{"name":"x","purpose":"P","team":"T","naming":{"template":"{x}"}}`, 422, `"field":"naming.template"`},
		{`{"name":"x","purpose":"P","team":"T","naming":{"duplicates":"no"}}`, 422, `"field":"naming.duplicates"`},
		{`{"name":"x","purpose":"P","team":"T","naming":{"time_zone":"x"}}`, 422, `"field":"naming.time_zone"`},
		{`{"name":"x","purpose":"P","team":"T","naming":{"unique":true}}`, 422, `"field":"naming.unique"`},
		{`{"name":"x","purpose":"P","team":"T","access":"public"}`, 422, `"field":"access"`},
		{`{"name":"x","purpose":"P","team":"T","max_file_bytes":0}`, 422, `"field":"max_file_bytes"`},
		{`{"name":"x","purpose":"P","team":"T","retention":7}`, 422, `"field":"retention"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"dayz":7}}`, 422, `"field":"retention.dayz"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"min_days":"7"}}`, 422, `"field":"retention.min_days"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"min_days":7.5}}`, 422, `"field":"retention.min_days"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"min_days":-1}}`, 422, `"field":"retention.min_days"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"min_days":3651}}`, 422, `"field":"retention.min_days"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"min_days":1e99}}`, 422, `"field":"retention.min_days"`},
		{`{"name":"x","purpose":"P","team":"T","retention":{"min_days":7,"alert_after_days":8}}`, 422, `"field":"retention.alert_after_days"`},
		{`[]`, 400, "bad_request"},
		{`null`, 400, "bad_request"},
		{`{"name":"x"} {}`, 400, "bad_request"},
		{``, 400, "bad_request"},
		{`{"name":"` + strings.Repeat("x", 2<<20) + `"}`, 400, "bad_request"},
	} {
		r := f.do(admin, "POST", "/v1/isp/-/channels", []byte(c.body), header("Content-Type", "application/json"), header("Accept", "application/json"))
		f.want(c.body[:min(60, len(c.body))], r, c.status, c.text)
	}
	f.want("no such group", f.post(admin, "/v1/x/-/channels", `{"name":"x","purpose":"P","team":"T"}`), 404, "group x")
	relation := `{"name":"x","purpose":"P","team":"T","accounts":%s}`
	for accounts, text := range map[string]string{`[]`: "at least one", `["isp/nobody"]`: "isp/nobody", `["site"]`: "{group}/{account}", `["isp/site","isp/site"]`: "twice"} {
		f.want(accounts, f.post(admin, "/v1/isp/logs/publishers", fmt.Sprintf(relation, accounts)), 422, text)
		f.want(accounts, f.post(admin, "/v1/isp/logs/subscriptions", fmt.Sprintf(relation, accounts)), 422, text)
	}
	f.want("form for a change", f.do(admin, "PATCH", "/v1/isp/-", []byte(`{"title":"x"}`), header("Content-Type", "text/plain"), header("If-Match", `"1"`)), 400, "Content-Type")
	f.want("plain JSON for a change", f.do(admin, "PATCH", "/v1/isp/-", []byte(`{"title":"By curl --json"}`), header("Content-Type", "application/json"), header("If-Match", `"1"`)), 200, "By curl --json")
	f.want("form", f.do(admin, "POST", "/v1/-/groups", []byte(`{"name":"x"}`), header("Content-Type", "text/plain")), 400, "Content-Type")
	for _, l := range []string{"0", "1001", "x"} {
		f.want("limit "+l, f.do(admin, "GET", "/v1/-/groups?limit="+l, nil), 400, "limit")
	}
	f.want("lock everyone out", f.patch(admin, "/v1/it/-/accounts/admin", `"2"`, `{"disabled":true}`), 409, "last administrator")
}

func TestPages(t *testing.T) {
	f := withAdmin(t)
	type page struct {
		Items []struct{ Name string }
		Next  *string
	}
	var got []string
	after := ""
	for range 5 {
		var p page
		f.must(json.Unmarshal([]byte(f.do(site, "GET", "/v1/-/groups?limit=2&after="+after, nil).text), &p))
		for _, i := range p.Items {
			got = append(got, i.Name)
		}
		if p.Next == nil {
			break
		}
		after = *p.Next
	}
	if fmt.Sprint(got) != "[billing isp it]" {
		t.Errorf("groups are %v", got)
	}
	f.want("exactly one page", f.do(site, "GET", "/v1/-/groups?limit=3", nil), 200, `"next":null`)
	f.want("past the end", f.do(site, "GET", "/v1/-/groups?after=zzz", nil), 200, `{"items":[],"next":null}`+"\n")
}

func TestCredentials(t *testing.T) {
	f := withAdmin(t)
	for _, c := range []struct{ as, path, whose string }{
		{site, "/v1/~/credentials", site},
		{admin, "/v1/isp/-/accounts/colleague/credentials", "isp/colleague"},
	} {
		var made struct{ ID, Secret string }
		r := f.want("create", f.post(c.as, c.path, `{"type":"secret","title":"new"}`), 201, "panama_")
		f.must(json.Unmarshal([]byte(r.text), &made))
		f.secrets["new"] = made.Secret
		as := func(r *http.Request) { r.SetBasicAuth(c.whose, made.Secret) }
		f.want("use it", f.do("", "GET", "/v1/~", nil, as), 200, `"account":"`+c.whose+`"`)
		list := f.want("list", f.do(c.as, "GET", c.path, nil), 200, made.ID)
		if strings.Contains(list.text, "panama_") || !strings.Contains(list.text, `"created_by":"`+c.as+`"`) {
			t.Errorf("list is %s", list.text)
		}
		f.want("revoke", f.do(c.as, "DELETE", c.path+"/"+made.ID, nil), 204, nothing)
		f.want("revoke again", f.do(c.as, "DELETE", c.path+"/"+made.ID, nil), 404, "")
		f.want("use it", f.do("", "GET", "/v1/~", nil, as), 401, "")
		f.want("no title", f.post(c.as, c.path, `{"type":"secret","title":" "}`), 422, "title")
		f.want("unknown type", f.post(c.as, c.path, `{"type":"x","title":"x"}`), 422, "type")
		f.want("confused", f.post(c.as, c.path, `{"type":"secret","title":"x","ca":"x"}`), 422, "nothing to do with")
	}
	f.want("no such account", f.post(admin, "/v1/isp/-/accounts/x/credentials", `{"type":"secret","title":"x"}`), 404, "")
	if strings.Contains(f.log.String(), "panama_") {
		t.Error("a secret was logged")
	}
}

func TestDisabledAccount(t *testing.T) {
	f := withAdmin(t)
	f.want("before", f.do(site, "GET", "/v1/~", nil), 200, `"on":"isp/logs"`)
	f.want("disable", f.patch(admin, "/v1/isp/-/accounts/site", `"1"`, `{"disabled":true}`), 200, "")
	f.want("after", f.do(site, "GET", "/v1/~", nil), 401, "")
}

func TestTransferPort(t *testing.T) {
	f := withAdmin(t)
	s := httptest.NewServer(f.api.Handler(api.Transfer, api.NoCertificates))
	defer s.Close()
	f.server.Close()
	f.server = s
	data := []byte("x")
	f.stage(site, data, "f")
	f.want("publish", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil), 201, "")
	f.want("list", f.do("billing/reader", "GET", "/v1/isp/logs/subscriptions/archive/messages", nil), 200, "f")
	f.want("who am I", f.do(site, "GET", "/v1/~", nil), 200, site)
	f.want("policy", f.do(site, "GET", "/v1/-/util/policy", nil), 200, "sha256")
	for _, p := range []string{"/v1/-/groups", "/v1/isp/-", "/v1/isp/-/accounts/site", "/v1/isp/-/channels"} {
		f.want(p, f.do(admin, "GET", p, nil), 404, "management port")
	}
	for _, p := range []string{"/v1/isp/logs", "/v1/isp/logs/subscriptions", "/v1/isp/logs/subscriptions/archive"} {
		f.want(p, f.do(admin, "GET", p, nil), 404, "")
	}
	f.want("create", f.post(admin, "/v1/-/groups", `{"name":"x"}`), 404, "management port")
}

func TestOtherSites(t *testing.T) {
	f := withAdmin(t)
	evil := header("Sec-Fetch-Site", "cross-site")
	f.want("change", f.do(admin, "POST", "/v1/-/groups", []byte(`{"name":"x"}`), header("Content-Type", "application/json"), evil), 403, "other web sites")
	f.want("by Origin", f.do(admin, "POST", "/v1/-/groups", []byte(`{"name":"x"}`), header("Content-Type", "application/json"), header("Origin", "https://evil.example")), 403, "other web sites")
	f.want("same site", f.do(admin, "POST", "/v1/-/groups", []byte(`{"name":"x"}`), header("Content-Type", "application/json"), header("Sec-Fetch-Site", "same-origin")), 201, "")
}

func TestUtilities(t *testing.T) {
	f := withAdmin(t)
	quota := int64(12)
	f.storage.Settings.StagingQuota = &quota
	if r := f.do("", "GET", "/v1/-/util/time", nil); r.StatusCode != 200 || len(r.text) != 11 {
		t.Errorf("time: %d %q", r.StatusCode, r.text)
	}
	f.want("time in JSON", f.do("", "GET", "/v1/-/util/time", nil, header("Accept", "application/json")), 200, `{"time":1`)
	f.want("policies", f.do(site, "GET", "/v1/-/util/policy", nil), 200,
		"fingerprint_algorithms\tsha256\nmax_file_bytes\t\nstaging_days\t7\nstaging_quota_bytes\t12\nmax_wait_seconds\t60\n")
	f.api.Version = "v1.2.3"
	f.want("version", f.do(site, "GET", "/v1/-/util/version", nil), 200, "v1.2.3\n")
	f.want("version in JSON", f.do(site, "GET", "/v1/-/util/version", nil, header("Accept", "application/json")), 200, `{"version":"v1.2.3"}`)
	f.want("version for a stranger", f.do("", "GET", "/v1/-/util/version", nil), 401, "say who you are")
	f.want("policies in JSON", f.do(site, "GET", "/v1/-/util/policy", nil, header("Accept", "application/json")), 200, `"max_file_bytes":null`)
	f.want("algorithm", f.do(site, "GET", "/v1/-/util/policy/fingerprint_algorithms", nil), 200, "sha256\n")
	f.want("no limit", f.do(site, "GET", "/v1/-/util/policy/max_file_bytes", nil), 200, "\n")
	f.want("no limit in JSON", f.do(site, "GET", "/v1/-/util/policy/max_file_bytes", nil, header("Accept", "application/json")), 200, "null\n")
	f.want("unknown", f.do(site, "GET", "/v1/-/util/policy/x", nil), 404, "")
	f.want("nobody", f.do("", "GET", "/v1/-/util/policy", nil), 401, "")
	f.want("own quota", f.patch(admin, "/v1/isp/-/accounts/site", `"1"`, `{"staging_quota_bytes":34}`), 200, "")
	f.want("own quota", f.do(site, "GET", "/v1/-/util/policy/staging_quota_bytes", nil), 200, "34\n")

	for in, out := range map[string]string{
		"Q3+report+(final).csv":           "Q3_report_final.csv",
		"already-fine_1.0~x.tar.gz":       "already-fine_1.0~x.tar.gz",
		"a__b_.c":                         "a__b_.c",
		".hidden":                         "_.hidden",
		"-rf":                             "_-rf",
		"~":                               "_~",
		"%2Fetc%2Fpasswd":                 "_etc_passwd",
		"..%2Fx":                          "_.._x",
		"%E6%97%A5%E6%9C%AC.csv":          "_.csv",
		"%E6%97%A5":                       "_",
		"a%00%0Ab":                        "a_b",
		"a%00b":                           "a_b",
		"a%00.b%00":                       "a.b",
		"%FF":                             "_",
		strings.Repeat("x", 300) + ".csv": strings.Repeat("x", 196) + ".csv",
	} {
		r := f.want("filename "+in, f.do(site, "GET", "/v1/-/util/filename?text="+in, nil), 200, out+"\n")
		if err := model.CheckName(strings.TrimSpace(r.text)); err != nil {
			t.Errorf("%s: %v", in, err)
		}
	}
	f.want("no text", f.do(site, "GET", "/v1/-/util/filename", nil), 422, "text")
	f.want("too much text", f.do(site, "GET", "/v1/-/util/filename?text="+strings.Repeat("x", 1001), nil), 422, "text")
}

func TestStagingQuota(t *testing.T) {
	f := newFixture(t)
	quota := int64(1000)
	f.storage.Settings.StagingQuota = &quota
	a, b, c := contenttest.Data(600), contenttest.Data(400), contenttest.Data(1)
	f.stage(site, a, "a")
	f.want("too much", f.do(site, "PUT", staging(contenttest.Data(401)), contenttest.Data(401)), 413, "400 of 1000 bytes")
	f.stage(site, b, "b")
	f.want("one byte more", f.do(site, "PUT", staging(c), c), 413, "0 of 1000")
	f.want("stage again", f.do(site, "PUT", staging(a), a), 200, "already held")

	// A file counts even if somebody else in the group has it, so that the
	// quota does not reveal it.
	f.stage("isp/colleague", c, "c")
	f.want("held by a colleague", f.do(site, "PUT", staging(c), c), 413, "0 of 1000")

	// Publishing and discarding both make room.
	f.want("publish", f.do(site, "POST", staging(a)+"/publish?channel=isp/logs", nil), 201, "")
	f.want("after publishing", f.do(site, "PUT", staging(c), c), 200, "already held")
	f.want("discard", f.do(site, "DELETE", staging(b), nil), 204, nothing)
	d := contenttest.Data(999)
	f.stage(site, d, "d")
	f.want("full", f.do(site, "PUT", staging(b), b), 413, "")

	// What was accepted stays accepted, if the limit is then lowered.
	quota = 10
	f.want("stage again", f.do(site, "PUT", staging(d), d), 200, "already held")
}

// Uploads that have only just begun count too. Otherwise a client could start
// any number at once.
func TestStagingQuotaIsSharedByUploads(t *testing.T) {
	f := newFixture(t)
	quota := int64(1000)
	f.storage.Settings.StagingQuota = &quota
	a, b := contenttest.Data(600), contenttest.Data(500)
	r, w := io.Pipe()
	done := make(chan error)
	go func() {
		_, err := f.storage.Upload(ctx, account(site), contenttest.Fingerprint(a), "", 0, r)
		done <- err
	}()
	w.Write(a[:1])
	f.want("second upload", f.do(site, "PUT", staging(b), b), 413, "400 of 1000")
	f.want("somebody else's", f.do("isp/colleague", "PUT", staging(b), b), 201, "")
	w.CloseWithError(io.ErrUnexpectedEOF)
	if err := <-done; err == nil {
		t.Error("the broken upload claims to have worked")
	}
	f.want("while it is unfinished", f.do(site, "PUT", staging(b), b), 413, "400 of 1000")
	f.want("resume it", f.do(site, "PUT", staging(a), a), 201, "")
}

// held is a content store in which writing waits before it has done anything.
type held struct {
	content.Store
	started, proceed chan struct{}
}

func (h held) Write(ctx context.Context, owner string, fp model.Fingerprint, offset int64, r io.Reader) (int64, content.Key, error) {
	h.started <- struct{}{}
	select {
	case <-h.proceed:
	case <-time.After(2 * time.Second): // it should not have come this far
	}
	return h.Store.Write(ctx, owner, fp, offset, r)
}

// There is a moment after an upload is allowed and before there is any trace of
// it on the disk. Many started at once must not all fit in the same space.
func TestStagingQuotaCountsUploadsAtOnce(t *testing.T) {
	f := newFixture(t)
	quota := int64(1000)
	f.storage.Settings.StagingQuota = &quota
	h := held{f.storage.Content, make(chan struct{}, 9), make(chan struct{})}
	f.storage.Content = h
	a, b := contenttest.Data(600), contenttest.Data(500)
	done := make(chan error)
	go func() {
		_, err := f.storage.Upload(ctx, account(site), contenttest.Fingerprint(a), "", 0, bytes.NewReader(a))
		done <- err
	}()
	<-h.started
	f.want("second upload", f.do(site, "PUT", staging(b), b), 413, "400 of 1000")
	if _, err := f.storage.Upload(ctx, account(site), contenttest.Fingerprint(b), "", 0, bytes.NewReader(b)); !errors.Is(err, core.ErrOverQuota) {
		t.Errorf("second upload, already allowed: %v", err)
	}
	close(h.proceed)
	f.must(<-done)
}

// Files that are already held need no upload, but still count. Any number asked
// for at once must not slip past the quota together.
func TestStagingQuotaCountsHeldFilesAtOnce(t *testing.T) {
	f := newFixture(t)
	var files [][]byte
	for range 24 {
		files = append(files, contenttest.Data(100))
		f.stage("isp/colleague", files[len(files)-1], "")
	}
	quota := int64(300)
	f.storage.Settings.StagingQuota = &quota
	var wg sync.WaitGroup
	var staged atomic.Int32
	for _, data := range files {
		wg.Go(func() {
			if ok, _ := f.storage.Accept(ctx, account(site), contenttest.Fingerprint(data), ""); ok {
				staged.Add(1)
			}
		})
	}
	wg.Wait()
	if n := staged.Load(); n != 3 {
		t.Errorf("%d files of 100 bytes fitted in 300", n)
	}
}
