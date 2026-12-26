package api_test

import (
	"fmt"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/config"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/metrics"
)

const preview = "/v1/-/util/preview?channel=isp/logs"

func (f *fixture) change(path, body string) response {
	f.Helper()
	etag := f.do(admin, "GET", path, nil).Header.Get("ETag")
	return f.want("change", f.patch(admin, path, etag, body), 200, "")
}

func TestNamingPolicy(t *testing.T) {
	f := withAdmin(t)
	f.want("as it is", f.do(site, "GET", preview+"&name=x.log", nil), 200, "x.log\n")
	r := f.change("/v1/isp/logs", `{"naming":{"pattern":"[a-z]+[.]log","template":"{seq}-{name}","duplicates":"refuse"}}`)
	f.has("policy", r, `{"naming":{"pattern":"[a-z]+[.]log","template":"{seq}-{name}","duplicates":"refuse","time_zone":"UTC"},"access":"managed","max_file_bytes":null}`)
	r = f.change("/v1/isp/logs", `{"naming":{"time_zone":"Australia/Sydney","pattern":null}}`)
	f.has("changed", r, `{"naming":{"pattern":null,"template":"{seq}-{name}","duplicates":"refuse","time_zone":"Australia/Sydney"}}`)
	f.change("/v1/isp/logs", `{"naming":{"pattern":"[a-z]+[.]log"}}`)

	f.want("preview", f.do(site, "GET", preview+"&name=x.log", nil), 200, "1-x.log\n")
	f.want("preview of a publisher", f.do(site, "GET", "/v1/-/util/preview?channel=isp/logs:sites&name=x.log", nil), 200, "1-x.log\n")
	f.want("in JSON", f.do(site, "GET", preview+"&name=x.log", nil, header("Accept", "application/json")), 200, `{"name":"1-x.log"}`)
	f.want("refused", f.do(site, "GET", preview+"&name=X.log", nil), 422, "channel isp/logs takes only names that match [a-z]+[.]log")
	f.want("a code for scripts", f.do(site, "GET", preview+"&name=X.log", nil, header("Accept", "application/json")), 422, `"code":"name"`)
	f.want("nothing", f.do(site, "GET", preview, nil), 400, "")
	f.want("no channel", f.do(site, "GET", "/v1/-/util/preview?name=x", nil), 400, "{group}/{channel}")
	f.want("not a publisher", f.do(reader, "GET", preview+"&name=x.log", nil), 403, "")
	f.want("nobody", f.do("", "GET", preview+"&name=x.log", nil), 401, "")

	data := []byte("some data")
	f.want("upload", f.do(site, "PUT", staging(data)+"?name=X.log", data), 201, "")
	f.want("refused", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil), 422, "X.log does not")
	f.want("another name", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs&name=x.log", nil), 201, "\t1-x.log")
	f.want("repeated", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs&name=x.log", nil), 200, "\t1-x.log")
	f.change("/v1/isp/logs", `{"naming":null}`)
	f.has("the defaults", f.do(admin, "GET", "/v1/isp/logs", nil), `{"naming":{"pattern":null,"template":null,"duplicates":"allow","time_zone":"UTC"}}`)

	f.change("/v1/isp/logs", `{"max_file_bytes":10}`)
	large := []byte("eleven byte")
	f.want("upload", f.do(site, "PUT", staging(large), large), 201, "")
	f.want("too large", f.do(site, "POST", staging(large)+"/publish?channel=isp/logs", nil), 413, "channel isp/logs takes at most 10 bytes")
}

func TestOpenChannel(t *testing.T) {
	f, _ := withManager(t)
	const list = "/v1/isp/logs/subscriptions"
	own := `{"name":"mine","purpose":"P","team":"T","accounts":["` + reader + `"]}`
	f.want("managed", f.post(reader, list, own), 403, "channel manager")
	f.want("no such channel", f.post(reader, "/v1/isp/x/subscriptions", own), 404, "")
	f.change("/v1/isp/logs", `{"access":"open"}`)
	f.want("somebody else", f.post(reader, list, strings.Replace(own, reader, site, 1)), 403, "only yourself")
	f.want("others too", f.post(reader, list, strings.Replace(own, `"`+reader+`"`, `"`+reader+`","`+site+`"`, 1)), 403, "only yourself")
	f.want("no record", f.post(reader, list, `{"name":"mine","accounts":["`+reader+`"]}`), 422, "purpose")
	f.want("nobody", f.do("", "POST", list, []byte(own), header("Content-Type", "application/json")), 401, "")
	r := f.want("subscribe", f.post(reader, list, own), 201, "")
	f.has("on record", r, `{"created_by":"`+reader+`"}`)
	id := f.send([]byte("for the new one"), "x")
	f.want("collect", f.do(reader, "GET", list+"/mine/messages", nil), 200, id)
	f.want("change it", f.patch(reader, list+"/mine", r.Header.Get("ETag"), `{"accounts":["`+site+`"]}`), 403, "channel manager")
	f.want("a manager adds others", f.post(manager, list, strings.Replace(strings.Replace(own, "mine", "theirs", 1), reader, site, 1)), 201, "")
	f.want("other things are not open", f.post(reader, "/v1/isp/logs/publishers", strings.Replace(own, "mine", "p", 1)), 403, "")
	f.want("leave", f.post(reader, list+"/mine/end", `{"reason":"done"}`), 200, "")
}

func TestBacklog(t *testing.T) {
	f, _ := withManager(t)
	const list = "/v1/isp/logs/subscriptions"
	f.api.Events = metrics.NewEvents()
	// These files are older than the alert allows, but not than the guarantee.
	now := f.storage.Now
	at := now().Truncate(time.Second)
	f.storage.Now = func() time.Time { return at.Add(-10 * 24 * time.Hour) }
	first, second := f.send([]byte("the first"), "1"), f.send([]byte("the second"), "2")
	f.storage.Now = func() time.Time { return at }
	add := func(name, rest string) response {
		return f.post(manager, list, `{"name":"`+name+`","purpose":"P","team":"T","accounts":["`+reader+`"]`+rest+`}`)
	}
	f.has("without", f.want("without", add("without", ""), 201, ""), `{"backlog":false,"pending_messages":0,"oldest_pending":null}`)
	with := f.want("with", add("with", `,"backlog":true`), 201, "")
	f.has("with", with, `{"backlog":true,"pending_messages":2,"health":"current"}`)
	var about struct {
		Created string `json:"created"`
		Oldest  string `json:"oldest_pending"`
	}
	f.decode(with, &about)
	if about.Oldest != about.Created {
		t.Errorf("a file has waited since %s for a subscription that began at %s", about.Oldest, about.Created)
	}
	if got := f.want("list", f.do(reader, "GET", list+"/with/messages", nil), 200, first).text; strings.Count(got, "\n") != 2 || strings.Index(got, first) > strings.Index(got, second) {
		t.Errorf("it is owed %q", got)
	}
	f.want("collect what is old", f.do(reader, "GET", list+"/with/messages/"+first+"/content", nil), 200, "the first")
	f.want("but not without", f.do(reader, "GET", list+"/without/messages/"+first+"/content", nil), 404, "")
	f.want("too late to choose", f.patch(manager, list+"/without", `"1"`, `{"backlog":true}`), 422, "only be chosen when it is created")
	f.want("or to change", f.patch(manager, list+"/with", with.Header.Get("ETag"), `{"backlog":null}`), 422, "only be chosen when it is created")
	f.want("saying it again", f.patch(manager, list+"/with", with.Header.Get("ETag"), `{"backlog":true,"title":"T"}`), 200, `"title":"T"`)
	f.want("the record", f.do(admin, "GET", "/v1/-/audit?limit=3", nil), 200, `"backlog":2`)

	// Whatever says how long files have waited goes by when they were first owed.
	f.want("what to ask", f.do(admin, "GET", list+"/with/follow-up", nil), 200, "2 files are waiting (19 bytes), the oldest since "+at.UTC().Format("Monday 2 January 2006"))
	f.want("metrics", f.do(manager, "GET", "/v1/isp/-/metrics", nil), 200, fmt.Sprintf(`panama_subscription_oldest_pending_timestamp_seconds{group="isp",channel="logs",subscription="with"} %d`, at.Unix()))
	late := func(want bool) {
		f.Helper()
		since := `"subscription":"with","title":"T","team":"T","since":"` + at.UTC().Format(time.RFC3339) + `"`
		if got := f.want("attention", f.do(admin, "GET", "/v1/-/attention", nil), 200, "").text; strings.Contains(got, since) != want {
			f.Errorf("late should be %v: %s", want, got)
		}
	}
	late(false)
	f.storage.Now = func() time.Time { return at.Add(8 * 24 * time.Hour) }
	late(true)
}

func TestCourtesy(t *testing.T) {
	f, _ := withManager(t)
	const list = "/v1/isp/logs/subscriptions"
	first, second := f.send([]byte("the first"), "1"), f.send([]byte("the second"), "2")
	made := f.want("create", f.post(manager, list, `{"name":"look","purpose":"P","team":"T","courtesy":true,"backlog":true,"accounts":["`+reader+`"]}`), 201, "")
	f.has("create", made, `{"courtesy":true,"backlog":true,"review_by":null,"pending_messages":0,"health":"current","last_fetched":null}`)
	f.has("a review if asked", f.want("review", f.post(manager, list, `{"name":"dated","purpose":"P","team":"T","courtesy":true,"review_by":"2031-01-02","accounts":["`+reader+`"]}`), 201, ""), `{"review_by":"2031-01-02"}`)
	f.want("depends", f.post(manager, list, `{"name":"x","purpose":"P","team":"T","courtesy":true,"depends":"D","accounts":["`+reader+`"]}`), 422, "nothing can depend on a courtesy")
	f.want("queue", f.post(manager, list, `{"name":"x","purpose":"P","team":"T","courtesy":true,"queue":true,"accounts":["`+reader+`"]}`), 422, "cannot be a queue")
	f.want("become ordinary", f.patch(manager, list+"/look", made.Header.Get("ETag"), `{"courtesy":false}`), 422, "only be chosen when it is created")

	const messages = list + "/look/messages"
	names := func(what string, r response, want ...string) {
		f.Helper()
		var got []string
		for l := range strings.Lines(f.want(what, r, 200, "").text) {
			got = append(got, strings.SplitN(l, "\t", 2)[0])
		}
		if !slices.Equal(got, want) {
			f.Errorf("%s: got %v, want %v", what, got, want)
		}
	}
	names("list", f.do(reader, "GET", messages, nil), first, second)
	f.want("fetch", f.do(reader, "GET", messages+"/"+first+"/content", nil), 200, "the first")
	names("list again", f.do(reader, "GET", messages, nil), first, second)
	f.want("acknowledge", f.do(reader, "POST", messages+"/"+first+"/ack?fingerprint="+contenttest.Fingerprint([]byte("the first")).String(), nil), 409, "nothing to acknowledge")
	names("after", f.do(reader, "GET", messages+"?after="+first, nil), second)
	f.want("after nothing", f.do(reader, "GET", messages+"?after=nothing", nil), 404, "")

	// This is how to hear of what is new.
	got := make(chan response, 1)
	go func() { got <- f.do(reader, "GET", messages+"?wait=30&after="+second, nil) }()
	time.Sleep(100 * time.Millisecond)
	select {
	case r := <-got:
		t.Fatalf("it did not wait: %s", r.text)
	default:
	}
	third := f.send([]byte("the third"), "3")
	names("what is new", <-got, third)

	// Nobody is chased about it, but it is on record, and so is a channel that has no
	// other readers.
	f.want("follow up", f.do(admin, "GET", list+"/look/follow-up", nil), 200, "This is a courtesy")
	f.want("end the other", f.post(manager, list+"/archive/end", `{"reason":"Testing"}`), 200, "")
	f.has("channel", f.do(admin, "GET", "/v1/isp/logs", nil), `{"readers":0}`)
	f.want("impact", f.do(admin, "GET", "/v1/isp/logs/impact", nil), 200, `"name":"look"`)
	now := f.storage.Now
	f.storage.Now = func() time.Time { return now().Add(1000 * 24 * time.Hour) }
	attention := f.want("attention", f.do(admin, "GET", "/v1/-/attention", nil), 200, `"kind":"no_readers","group":"isp","channel":"logs"`)
	if strings.Contains(attention.text, `"subscription":"look"`) {
		t.Errorf("somebody would be asked about it: %s", attention.text)
	}
}

func TestSeeSettings(t *testing.T) {
	f := withAdmin(t)
	var err error
	f.api.Configuration, err = config.Default().Map()
	f.must(err)
	f.has("settings", f.want("settings", f.do(admin, "GET", "/v1/-/settings", nil), 200, ""), `{"staging_days":7,"record_days":400,"max_file_bytes":null,"client_cas":[]}`)
	f.want("not for others", f.do(site, "GET", "/v1/-/settings", nil), 403, "administrator")
}

func TestAddress(t *testing.T) {
	f := newFixture(t)
	ask := func(what, want string) {
		t.Helper()
		f.want(what, f.do(site, "GET", "/v1/-/util/address", nil), 200, want+"\n")
	}
	at := func(s string) net.Addr {
		a, err := net.ResolveTCPAddr("tcp", s)
		f.must(err)
		return a
	}
	host, _, _ := net.SplitHostPort(strings.TrimPrefix(f.server.URL, "http://"))
	f.api.Transfer = at("0.0.0.0:8480")
	ask("the name that was used, and the other port", "http://"+host+":8480")
	f.api.Transfer = at("127.0.0.9:8480")
	ask("only here", "http://127.0.0.9:8480")
	f.api.Transfer, f.api.TransferHTTPS = at("[::1]:9"), true
	ask("IPv6", "https://[::1]:9")
	f.api.Address = "https://panama.example"
	ask("what the settings say", "https://panama.example")
	f.has("JSON", f.do(site, "GET", "/v1/-/util/address", nil, header("Accept", "application/json")), `{"transfer":"https://panama.example"}`)
}

func TestLibrary(t *testing.T) {
	f := newFixture(t)
	f.api.Library = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "library ", r.URL.Path) })
	for _, path := range []string{"/help/index.md", "/files/panama.sh"} {
		f.want("anybody", f.do("", "GET", path, nil), 200, "library "+path)
	}
	f.want("and nothing else", f.do("", "GET", "/v1/~", nil), 401, "")
}

func TestReasonInLog(t *testing.T) {
	f := newFixture(t)
	f.want("a wrong address", f.do(site, "GET", "/v1/-/util/policy/nothing", nil), 404, "")
	f.want("a browser", f.do("", "GET", "/v1/~", nil, header("Panama-Account", "isp/site1"), header("Accept-Language", "en")), 401, "")
	f.want("a success", f.do(site, "GET", "/v1/~", nil), 200, "")
	lines := strings.Split(strings.TrimSpace(f.log.String()), "\n")
	for i, want := range []string{"status=404", "status=401", "status=200"} {
		if line := lines[len(lines)-3+i]; !strings.Contains(line, want) || strings.Contains(line, "why=") != (i < 2) {
			t.Errorf("line %d: %s", i, line)
		}
	}
	if !strings.Contains(f.log.String(), "came from a browser") {
		t.Errorf("no reason in %s", f.log.String())
	}
}
