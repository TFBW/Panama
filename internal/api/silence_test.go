package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/library"
	"github.com/TFBW/Panama/internal/metrics"
)

const (
	logsPath    = "/v1/isp/logs"
	sitesPath   = "/v1/isp/logs/publishers/sites"
	archivePath = "/v1/isp/logs/subscriptions/archive"
	days        = 24 * time.Hour
)

func (f *fixture) later(d time.Duration) { f.ahead.Add(int64(d)) }

func (f *fixture) decode(r response, into any) {
	f.Helper()
	if err := json.Unmarshal([]byte(r.text), into); err != nil {
		f.Fatalf("%v in %q", err, r.text)
	}
}

func read(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// ask is post, wanting errors as JSON.
func (f *fixture) ask(as, path, body string) response {
	f.Helper()
	return f.do(as, "POST", path, []byte(body), header("Content-Type", "application/json"), header("Accept", "application/json"))
}

// The whole story: a subscriber goes silent, somebody notices, and it returns.
func TestSilence(t *testing.T) {
	f := withAdmin(t)
	get := func() response { t.Helper(); return f.want("get", f.do(site, "GET", archivePath, nil), 200, "{") }
	f.has("new", get(), `{"health":"current","last_seen":null,"last_fetched":null,"last_acknowledged":null,"missed_messages":0,"last_missed":null,"silenced_until":null}`)

	// It works.
	data := []byte("some data")
	id := f.send(data, "one")
	f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 200, "some data")
	f.want("acknowledge", f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint(data).String(), nil), 200, "")
	f.must(f.storage.RecordSeen(ctx))
	for _, field := range []string{"last_seen", "last_fetched", "last_acknowledged"} {
		if r := get(); strings.Contains(r.text, `"`+field+`":null`) {
			t.Errorf("%s is missing: %s", field, r.text)
		}
	}
	f.has("account", f.do(admin, "GET", "/v1/isp/-/accounts/colleague", nil), `{"last_seen":null}`)
	if r := f.do(admin, "GET", "/v1/billing/-/accounts/reader", nil); strings.Contains(r.text, `"last_seen":null`) {
		t.Error(r.text)
	}
	if r := f.do(reader, "GET", "/v1/~/credentials", nil); strings.Contains(r.text, `"last_used":null`) {
		t.Error(r.text)
	}

	// It stops.
	f.send([]byte("more"), "two")
	f.later(6 * days)
	f.has("after 6 days", get(), `{"health":"current","pending_messages":1}`)
	f.later(2 * days)
	f.has("after 8 days", get(), `{"health":"late"}`)
	var ask struct {
		Purpose  string `json:"channel_purpose"`
		Draft    string
		Loss     time.Time `json:"first_loss"`
		Interval *float64  `json:"usual_interval_hours"`
	}
	f.decode(f.want("follow up", f.do(site, "GET", archivePath+"/follow-up", nil), 200, "1 file is waiting"), &ask)
	if left := ask.Loss.Sub(f.storage.Now()); ask.Purpose != "Testing" || ask.Interval != nil || left < 6*days-time.Minute || left > 6*days {
		t.Errorf("follow-up is %+v", ask)
	}

	// Somebody asks for time.
	until := f.storage.Now().Add(3 * days).UTC().Truncate(time.Second).Format(time.RFC3339)
	f.has("silence", f.want("silence", f.post(admin, archivePath+"/silence", `{"until":"`+until+`","note":"They are moving house"}`), 200, "{"), `{"health":"late","silenced_until":"`+until+`"}`)
	f.want("notes", f.do(site, "GET", archivePath+"/notes", nil), 200, `"author":"it/admin","text":"Alerts are silenced until `+until+`: They are moving house"`)
	f.later(4 * days)
	f.has("the silence is over", get(), `{"silenced_until":null,"health":"late"}`)

	// Too late: after 15 days, somebody else needs the space.
	f.later(3 * days)
	f.has("kept for now", get(), `{"health":"late","pending_messages":1}`)
	f.storage.Settings.MinFree = 1
	f.want("no room for it", f.do(site, "PUT", staging([]byte("x")), []byte("x")), 507, "")
	f.storage.Settings.MinFree = 0
	if _, ok, err := f.storage.Catalogue.Reclaim(ctx, f.storage.Now(), 10); !ok || err != nil {
		t.Fatal(ok, err)
	}
	f.has("lost", get(), `{"health":"missing_data","missed_messages":1,"pending_messages":0}`)

	// It comes back.
	data = []byte("a third")
	id = f.send(data, "three")
	f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 200, "a third")
	f.has("fetching proves nothing", get(), `{"health":"missing_data"}`)
	f.want("acknowledge", f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint(data).String(), nil), 200, "")
	f.has("back", get(), `{"health":"current","missed_messages":1}`)
}

func TestSilenceRefusals(t *testing.T) {
	f := withAdmin(t)
	future := time.Now().Add(days).Format(time.RFC3339)
	long := strings.Repeat("x", 9990)
	for body, field := range map[string]string{
		`{"note":"x"}`:                                     "until",
		`{"until":"tomorrow","note":"x"}`:                  "until",
		`{"until":"2020-01-01T00:00:00Z","note":"x"}`:      "until",
		`{"until":7,"note":"x"}`:                           "until",
		`{"until":"` + future + `"}`:                       "note",
		`{"until":"` + future + `","note":" "}`:            "note",
		`{"until":"` + future + `","note":"` + long + `"}`: "note",
		`{"until":null}`:                                   "note",
		`{"until":null,"note":"x","x":1}`:                  "x",
	} {
		f.want(body[:min(len(body), 60)], f.ask(admin, archivePath+"/silence", body), 422, `"field":"`+field+`"`)
	}
	f.want("end early", f.post(admin, archivePath+"/silence", `{"until":"`+future+`","note":"x"}`), 200, "")
	f.has("end early", f.want("end", f.post(admin, archivePath+"/silence", `{"until":null,"note":"They are back"}`), 200, ""), `{"silenced_until":null}`)
	f.want("the note", f.do(site, "GET", archivePath+"/notes?limit=1", nil), 200, "Alerts are on again: They are back")
	f.want("no such thing", f.post(admin, archivePath+"x/silence", `{"until":null,"note":"x"}`), 404, "")
}

func TestNotes(t *testing.T) {
	f := withAdmin(t)
	type page struct {
		Items []struct{ ID, Author, Text, Time string }
		Next  *string
	}
	for _, path := range []string{logsPath, sitesPath, archivePath} {
		f.want("none yet", f.do(site, "GET", path+"/notes", nil), 200, `{"items":[],"next":null}`)
		for i := range 3 {
			f.want("add", f.post(reader, path+"/notes", fmt.Sprintf(`{"text":"Note %d on %s"}`, i, path)), 201, `"author":"billing/reader"`)
		}
		var first, second page
		f.decode(f.do(site, "GET", path+"/notes?limit=2", nil), &first)
		if len(first.Items) != 2 || first.Next == nil || first.Items[0].Text != "Note 2 on "+path {
			t.Fatalf("%s: %+v", path, first)
		}
		f.decode(f.do(site, "GET", path+"/notes?limit=2&after="+*first.Next, nil), &second)
		if len(second.Items) != 1 || second.Next != nil || second.Items[0].Text != "Note 0 on "+path {
			t.Fatalf("%s: %+v", path, second)
		}
		f.want("empty", f.ask(site, path+"/notes", `{"text":" "}`), 422, `"field":"text"`)
		f.want("too long", f.ask(site, path+"/notes", `{"text":"`+strings.Repeat("x", 10001)+`"}`), 422, `"field":"text"`)
		f.want("forged", f.ask(site, path+"/notes", `{"text":"x","author":"it/admin"}`), 422, `"field":"author"`)
		f.want("by nobody", f.post("", path+"/notes", `{"text":"x"}`), 401, "")
		f.want("bad page", f.do(site, "GET", path+"/notes?after=x", nil), 404, "")
		f.want("no such thing", f.post(site, path+"x/notes", `{"text":"x"}`), 404, "")

		// A change leaves a note.
		f.want("change", f.patch(admin, path, `"1"`, `{"team":"Someone else"}`), 200, "")
		f.want("the change", f.do(site, "GET", path+"/notes?limit=1", nil), 200, `"author":"panama","text":"Changed by it/admin: team was \"Tests\"."`)
	}
}

func TestReconfirm(t *testing.T) {
	f := withAdmin(t)
	const about = `"purpose":"P","team":"T","accounts":["billing/reader"]`
	in := func(months int) string {
		return f.storage.Now().UTC().Truncate(days).AddDate(0, months, 0).Format(time.DateOnly)
	}
	path := logsPath + "/subscriptions/"
	f.has("by default", f.post(admin, logsPath+"/subscriptions", `{"name":"a",`+about+`}`), `{"review_by":"`+in(12)+`"}`)
	f.has("never", f.post(admin, logsPath+"/subscriptions", `{"name":"b",`+about+`,"review_by":null}`), `{"review_by":null}`)
	f.want("nonsense", f.ask(admin, logsPath+"/subscriptions", `{"name":"c",`+about+`,"review_by":"2027-02-30"}`), 422, `"field":"review_by"`)

	f.want("a stranger", f.do(site, "POST", path+"a/reconfirm", nil), 403, "")
	f.later(100 * days)
	f.has("a subscriber", f.want("reconfirm", f.do(reader, "POST", path+"a/reconfirm", nil), 200, ""), `{"review_by":"`+in(12)+`"}`)
	f.later(100 * days)
	f.has("an administrator", f.want("reconfirm", f.post(admin, path+"a/reconfirm", `{"note":"I asked them"}`), 200, ""), `{"review_by":"`+in(12)+`"}`)
	f.want("notes", f.do(site, "GET", path+"a/notes", nil), 200, `"author":"it/admin","text":"Confirmed that this is still needed. The next review is on `+in(12)+`. I asked them"`)
	f.want("too much", f.ask(admin, path+"a/reconfirm", `{"note":"`+strings.Repeat("x", 9990)+`"}`), 422, `"field":"note"`)
	f.want("not JSON", f.do(admin, "POST", path+"a/reconfirm", []byte("x"), header("Content-Type", "application/json")), 400, "")
	f.want("no such thing", f.do(admin, "POST", path+"x/reconfirm", nil), 404, "")
}

func TestImpact(t *testing.T) {
	f := withAdmin(t)
	f.send([]byte("x"), "x")
	f.want("more", f.post(admin, logsPath+"/subscriptions", `{"name":"billing","purpose":"P","team":"Billing","depends":"Invoices","accounts":["isp/colleague"]}`), 201, "")
	var got struct {
		Channel       struct{ Name string }
		Publishers    []struct{ Name string }
		Subscriptions []struct {
			Name, Team, Depends string
			Pending             int `json:"pending_messages"`
		}
	}
	f.decode(f.want("impact", f.do(site, "GET", logsPath+"/impact", nil), 200, "{"), &got)
	if s := fmt.Sprint(got); s != "{{logs} [{sites}] [{archive Tests  1} {billing Billing Invoices 0}]}" {
		t.Error(s)
	}
	f.want("no such channel", f.do(site, "GET", logsPath+"x/impact", nil), 404, "")
}

func TestMySubscriptions(t *testing.T) {
	f := withAdmin(t)
	type page struct {
		Items []struct{ Channel, Name string }
		Next  *string
	}
	var all, first, second page
	f.decode(f.want("all", f.do(reader, "GET", "/v1/~/subscriptions", nil), 200, "health"), &all)
	if s := fmt.Sprint(all.Items); s != "[{billing/usage archive} {isp/logs archive}]" || all.Next != nil {
		t.Error(s)
	}
	f.decode(f.do(reader, "GET", "/v1/~/subscriptions?limit=1", nil), &first)
	if first.Next == nil || len(first.Items) != 1 {
		t.Fatalf("%+v", first)
	}
	f.decode(f.do(reader, "GET", "/v1/~/subscriptions?limit=1&after="+*first.Next, nil), &second)
	if second.Next != nil || len(second.Items) != 1 || second.Items[0].Channel != "isp/logs" {
		t.Errorf("%+v", second)
	}
	f.want("none", f.do(site, "GET", "/v1/~/subscriptions", nil), 200, `{"items":[],"next":null}`)
	f.want("too many", f.do(site, "GET", "/v1/~/subscriptions?limit=1001", nil), 400, "limit")
}

func TestOverdue(t *testing.T) {
	f := withAdmin(t)
	get := func() response { t.Helper(); return f.want("get", f.do(site, "GET", sitesPath, nil), 200, "{") }
	f.want("expect", f.patch(admin, sitesPath, `"1"`, `{"expected_gap_hours":24}`), 200, "")
	f.has("new", get(), `{"overdue":false,"last_published":null}`)
	f.later(25 * time.Hour)
	f.has("nothing came", get(), `{"overdue":true,"last_published":null}`)
	f.send([]byte("x"), "x")
	f.has("something came", get(), `{"overdue":false}`)
	f.later(25 * time.Hour)
	f.has("and then stopped", get(), `{"overdue":true}`)
}

func TestMetrics(t *testing.T) {
	f := withAdmin(t)
	f.api.Events = metrics.NewEvents()
	data := contenttest.Data(1000)
	id := f.send(data, "x")
	f.want("fetch some", f.do(reader, "GET", archive+"/"+id+"/content", nil, header("Range", "bytes=0-99")), 206, "")
	f.want("fetch all", f.do(reader, "GET", archive+"/"+id+"/content", nil), 200, "")
	f.want("get it wrong", f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint(nil).String(), nil), 422, "")
	f.do("", "GET", "/v1/~", nil, func(r *http.Request) { r.SetBasicAuth(site, "wrong") })

	usage := []byte("usage")
	f.stage(site, usage, "u")
	sent := f.want("publish elsewhere", f.do(site, "POST", staging(usage)+"/publish?channel=billing/usage:routine", nil), 201, "billing/usage")
	f.want("fetch elsewhere", f.do(reader, "GET", "/v1/billing/usage/subscriptions/archive/messages/"+strings.Split(sent.text, "\t")[1]+"/content", nil), 200, "usage")
	f.stage(site, []byte("staged"), "s")

	group := f.want("one group", f.do(site, "GET", "/v1/isp/-/metrics", nil), 200, "# EOF")
	if ct := group.Header.Get("Content-Type"); !strings.HasPrefix(ct, "application/openmetrics-text") {
		t.Errorf("Content-Type is %q", ct)
	}
	const labels = `{group="isp",channel="logs",subscription="archive"}`
	for _, line := range []string{
		"panama_fetched_bytes_total" + labels + " 1100",
		"panama_ack_mismatches_total" + labels + " 1",
		"panama_subscription_pending_bytes" + labels + " 1000",
		"panama_subscription_late" + labels + " 0",
		`panama_messages_published_total{group="isp",channel="logs",publisher="sites"} 1`,
	} {
		if !strings.Contains(group.text, "\n"+line+"\n") {
			t.Errorf("no %q in\n%s", line, group.text)
		}
	}
	for _, secret := range []string{"billing", "panama_storage", "account=", "panama_auth", "seconds" + labels + " -"} {
		if strings.Contains(group.text, secret) {
			t.Errorf("the metrics of one group mention %q", secret)
		}
	}
	f.want("no such group", f.do(site, "GET", "/v1/x/-/metrics", nil), 404, "")
	f.want("nobody", f.do("", "GET", "/v1/isp/-/metrics", nil), 401, "")

	// One file that is damaged, and one that everybody has.
	f.want("acknowledge", f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint(data).String(), nil), 200, "")
	f.must(f.storage.Content.Keys(ctx, time.Now().Add(time.Hour), func(k content.Key) error {
		if fp, _ := k.Fingerprint(); fp != contenttest.Fingerprint(usage) {
			return nil
		}
		_, err := f.storage.Catalogue.Checked(ctx, k, time.Now(), false)
		return err
	}))
	f.want("no guarantee", f.patch(admin, "/v1/isp/logs", f.do(admin, "GET", "/v1/isp/logs", nil).Header.Get("ETag"), `{"retention":{"min_days":0}}`), 200, "")
	server := httptest.NewServer(f.api.MetricsHandler(func(context.Context) (metrics.Server, error) {
		return metrics.Server{Version: "v1.2.3", FreeBytes: 42, FloorBytes: 43, Certificates: map[string]time.Time{"transfer": time.Unix(1_800_000_000, 0)}}, nil
	}))
	defer server.Close()
	f.server.Close()
	f.server = server
	resp, err := http.Get(server.URL + "/metrics")
	f.must(err)
	all := read(t, resp)
	for _, want := range []string{
		`\npanama_auth_failures_total\{reason="[a-z_]+"\} [12]\n`,
		`\npanama_storage_used_bytes 1011\n`,
		`\npanama_staging_files\{group="isp",account="site"\} 1\n`,
		`\npanama_fetched_bytes_total\{group="billing",channel="usage",subscription="archive"\} 5\n`,
		`\npanama_build_info\{version="v1\.2\.3"\} 1\n`,
		`\npanama_storage_free_bytes 42\n`,
		`\npanama_storage_floor_bytes 43\n`,
		`\npanama_storage_damaged_files 1\n`,
		`\npanama_storage_reclaimable_bytes\{collected="yes"\} 1000\n`,
		`\npanama_storage_reclaimable_bytes\{collected="no"\} 0\n`,
		`\npanama_server_certificate_expiry_timestamp_seconds\{port="transfer"\} 1800000000\n`,
		`\npanama_channel_subscriptions\{group="billing",channel="usage"\} 1\n`,
		`\npanama_http_request_duration_seconds_count\{operation="GET /v1/\{group\}/\{channel\}/subscriptions/\{subscription\}/messages/\{message\}/content",code="206"\} 1\n`,
		`\npanama_http_request_duration_seconds_count\{operation="GET /v1/~",code="401"\} 1\n`,
		`\n# EOF\n$`,
	} {
		if !regexp.MustCompile(want).MatchString(all) {
			t.Errorf("no %s in\n%s", want, all)
		}
	}
	if resp, err = http.Get(server.URL + "/v1/~"); err != nil || resp.StatusCode != 404 {
		t.Errorf("the metrics port offers other things: %v, %v", resp, err)
	}
}

// Everything described is there, unless it says that it is only planned.
func TestEverythingDescribedIsThere(t *testing.T) {
	f := withAdmin(t)
	var err error
	f.api.Library, err = library.Handler()
	f.must(err)
	n := 0
	for path, ops := range openAPI().Paths {
		for method, node := range ops {
			var op struct {
				ID      string `yaml:"operationId"`
				Planned bool   `yaml:"x-panama-planned"`
			}
			if node.Decode(&op) != nil || op.ID == "" {
				continue
			}
			n++
			real := strings.NewReplacer("{page}", "index.md", "{file}", "panama.sh").Replace(path)
			real = regexp.MustCompile(`\{[a-z]+\}`).ReplaceAllString(real, "x")
			r, err := http.NewRequest(strings.ToUpper(method), f.server.URL+real, nil)
			f.must(err)
			r.SetBasicAuth(admin, f.secrets[admin])
			resp, err := f.client.Do(r)
			f.must(err)
			text := read(t, resp)
			there := resp.StatusCode != 405 && !strings.Contains(text, "no such address") && !strings.Contains(text, "page not found")
			if there == op.Planned {
				t.Errorf("%s %s: planned is %v, but the reply is %d %q", method, path, op.Planned, resp.StatusCode, text)
			}
		}
	}
	if n < 60 {
		t.Errorf("only %d operations", n)
	}
}
