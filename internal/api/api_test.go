package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/catalogue/sqlite"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/content/fsstore"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

var ctx = context.Background()

// fixture is a running server with some accounts. Groups isp and billing each
// have a channel, and isp/site publishes to both.
type fixture struct {
	*testing.T
	server  *httptest.Server
	client  *http.Client
	api     *api.Server
	storage *core.Storage
	secrets map[string]string
	ahead   atomic.Int64 // how far the server's clock is, as a time.Duration
	log     bytes.Buffer
}

func account(s string) model.AccountRef {
	r, err := model.ParseAccountRef(s)
	if err != nil {
		panic(err)
	}
	return r
}

func newFixture(t *testing.T) *fixture {
	dir := t.TempDir()
	files, err := fsstore.Open(filepath.Join(dir, "files"))
	if err != nil {
		t.Fatal(err)
	}
	cat, err := sqlite.Open(ctx, filepath.Join(dir, "panama.db"))
	if err != nil {
		t.Fatal(err)
	}
	settings := core.DefaultSettings
	settings.MinFree = 0 // the machine running the tests may have little
	f := &fixture{T: t, client: http.DefaultClient, secrets: map[string]string{}, storage: &core.Storage{Content: files, Catalogue: cat, Settings: settings}}
	f.storage.Now = func() time.Time { return time.Now().Add(time.Duration(f.ahead.Load())) }

	why := catalogue.About{Purpose: "Testing", Team: "Tests"}
	logs, usage := model.ChannelRef{Group: "isp", Channel: "logs"}, model.ChannelRef{Group: "billing", Channel: "usage"}
	site, reader := account("isp/site"), account("billing/reader")
	errs := []error{cat.CreateGroup(ctx, catalogue.Group{Name: "isp"}), cat.CreateGroup(ctx, catalogue.Group{Name: "billing"})}
	for _, a := range []string{"isp/site", "isp/colleague", "billing/sender", "billing/reader"} {
		errs = append(errs, cat.CreateAccount(ctx, catalogue.Account{Kind: catalogue.System, AccountRef: account(a)}))
		_, secret, err := f.storage.NewSecret(ctx, account(a), "", "test")
		errs = append(errs, err)
		f.secrets[a] = secret
	}
	publisher := func(c model.ChannelRef, name string, as ...model.AccountRef) {
		errs = append(errs, cat.CreatePublisher(ctx, catalogue.Publisher{PublisherRef: model.PublisherRef{ChannelRef: c, Publisher: name}, About: why, Accounts: as, Created: catalogue.Created{At: time.Now(), By: "test"}}))
	}
	for _, c := range []model.ChannelRef{logs, usage} {
		errs = append(errs, cat.CreateChannel(ctx, catalogue.Channel{Retention: catalogue.DefaultRetention, ChannelRef: c, About: why}))
		errs = append(errs, cat.CreateSubscription(ctx, catalogue.Subscription{SubscriptionRef: model.SubscriptionRef{ChannelRef: c, Subscription: "archive"}, About: why, Accounts: []model.AccountRef{reader}}))
	}
	publisher(logs, "sites", site, account("isp/colleague"))
	publisher(usage, "routine", site, account("billing/sender"))
	publisher(usage, "urgent", site)
	if err := errors.Join(errs...); err != nil {
		t.Fatal(err)
	}

	f.api = &api.Server{Storage: f.storage, Log: slog.New(slog.NewTextHandler(&f.log, nil)), IdleTimeout: time.Minute}
	f.server = httptest.NewServer(f.api.Handler(api.Management, api.NoCertificates))
	t.Cleanup(func() { f.server.Close(); cat.Close(); files.Close() })
	return f
}

type response struct {
	*http.Response
	text string
}

// do sends a request. Options are functions that adjust it.
func (f *fixture) do(as, method, path string, content []byte, options ...func(*http.Request)) response {
	f.Helper()
	r, err := http.NewRequest(method, f.server.URL+path, bytes.NewReader(content))
	if err != nil {
		f.Fatal(err)
	}
	if as != "" {
		r.SetBasicAuth(as, f.secrets[as])
	}
	for _, o := range options {
		o(r)
	}
	resp, err := f.client.Do(r)
	if err != nil {
		f.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		f.Fatal(err)
	}
	if err := checkReply(method, r.URL.Path, resp, string(b)); err != nil {
		f.Errorf("%s %s does not agree with api/openapi.yaml: %v", method, path, err)
	}
	return response{resp, string(b)}
}

func header(name, value string) func(*http.Request) {
	return func(r *http.Request) { r.Header.Set(name, value) }
}

// nothing is what want expects of a reply that must be empty.
const nothing = "(nothing)"

// want checks a reply. Text ending in a newline must be the whole of it, and
// any other text must be somewhere in it.
func (f *fixture) want(what string, r response, status int, text string) response {
	f.Helper()
	ok := strings.Contains(r.text, text)
	if text == nothing {
		ok = r.text == ""
	} else if strings.HasSuffix(text, "\n") {
		ok = r.text == text
	}
	if r.StatusCode != status || !ok {
		f.Errorf("%s: got %d %q, want %d and %q", what, r.StatusCode, r.text, status, text)
	}
	return r
}

func staging(data []byte) string {
	return "/v1/~/staging/" + contenttest.Fingerprint(data).String()
}

func (f *fixture) stage(as string, data []byte, name string) {
	f.Helper()
	f.want("stage", f.do(as, "PUT", staging(data)+"?name="+name, data), 201, "staged\n")
}

const site = "isp/site"

func TestUploadAndPublish(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(3 << 20)
	p := staging(data)
	f.want("progress before", f.do(site, "GET", p, nil), 200, "0\n")
	f.want("upload", f.do(site, "PUT", p+"?name=frob.log", data), 201, "staged\n")
	f.want("progress after", f.do(site, "GET", p, nil), 200, strconv.Itoa(len(data))+"\n")
	f.want("upload again", f.do(site, "PUT", p+"?name=frob.log", data), 200, "already held\n")

	first := f.want("publish", f.do(site, "POST", p+"/publish?channel=isp/logs&channel=billing/usage:urgent", []byte("Très bien")), 201, "isp/logs\t")
	lines := strings.Split(first.text, "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[1], "billing/usage\t") || !strings.HasSuffix(lines[0], "\tfrob.log") {
		t.Errorf("publish gave %q", first.text)
	}
	again := f.want("repeat", f.do(site, "POST", p+"/publish?channel=isp/logs&channel=billing/usage:urgent", []byte("Très bien")), 200, "")
	if again.text != first.text {
		t.Errorf("repeating gave %q, want %q", again.text, first.text)
	}
	f.want("publish differently", f.do(site, "POST", p+"/publish?channel=isp/logs", nil), 409, "already published")

	ps, err := f.storage.Catalogue.Pending(ctx, account("billing/reader"), model.SubscriptionRef{ChannelRef: model.ChannelRef{Group: "isp", Channel: "logs"}, Subscription: "archive"}, "", 10)
	if err != nil || len(ps) != 1 || ps[0].Description != "Très bien" || ps[0].Name != "frob.log" {
		t.Errorf("subscription is owed %+v, %v", ps, err)
	}
}

func TestResume(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(1 << 20)
	p, n := staging(data), len(data)

	// Promise the whole file, then break the connection partway.
	conn, err := net.Dial("tcp", f.server.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	r, _ := http.NewRequest("PUT", "http://x"+p, nil)
	r.SetBasicAuth(site, f.secrets[site])
	conn.Write([]byte("PUT " + p + " HTTP/1.1\r\nHost: x\r\nAuthorization: " + r.Header.Get("Authorization") + "\r\nContent-Length: " + strconv.Itoa(n) + "\r\n\r\n"))
	conn.Write(data[:600_000])
	conn.(*net.TCPConn).CloseWrite()
	io.ReadAll(conn)
	conn.Close()

	f.want("progress", f.do(site, "GET", p, nil), 200, "600000\n")
	if l := f.want("listing", f.do(site, "GET", "/v1/~/staging", nil), 200, "\t600000\tpartial\t"); strings.Count(l.text, "\n") != 1 {
		t.Errorf("listing is %q", l.text)
	}
	from := func(first int) func(*http.Request) {
		return header("Content-Range", "bytes "+strconv.Itoa(first)+"-"+strconv.Itoa(n-1)+"/"+strconv.Itoa(n))
	}
	f.want("resume too far on", f.do(site, "PUT", p, data[600_001:], from(600_001)), 409, "only 600000 bytes are held")
	f.want("resume", f.do(site, "PUT", p, data[600_000:], from(600_000)), 201, "staged\n")
}

// Browsers cannot wait for permission to send a file, so they ask for it first.
func TestAskBeforeSending(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(1000)
	fp := contenttest.Fingerprint(data).String()
	p := "/v1/~/staging/" + fp
	ask := func(by string, more ...func(*http.Request)) response {
		return f.do(by, "PUT", p+"?name=x", nil, append(more, header("Content-Range", "bytes */1000"))...)
	}
	asJSON := header("Accept", "application/json")
	f.want("nothing yet", ask(site), 200, "0\n")
	f.want("nothing was kept", f.do(site, "GET", "/v1/~/staging", nil), 200, nothing)
	f.want("refused", ask("billing/reader"), 403, "publisher")
	f.storage.Settings.MaxFile = 999
	f.want("too large", ask(site), 413, "999 bytes")
	f.storage.Settings.MaxFile, f.storage.Settings.MinFree = 0, 1
	f.want("no space", ask(site), 507, "space")
	f.storage.Settings.MinFree = 0
	f.want("wrong length", f.do(site, "PUT", p, nil, header("Content-Range", "bytes */999")), 400, "Content-Range")
	f.want("asking and sending", f.do(site, "PUT", p, data, header("Content-Range", "bytes */1000")), 400, "Content-Range")

	if _, err := f.storage.Upload(context.Background(), account(site), contenttest.Fingerprint(data), "x", 0, io.MultiReader(bytes.NewReader(data[:600]), errReader{})); err == nil {
		t.Fatal("a broken upload succeeded")
	}
	f.want("some", ask(site), 200, "600\n")
	f.want("some, as JSON", ask(site, asJSON), 200, `{"fingerprint":"`+fp+`","name":"x","held":600,"state":"partial"}`)
	f.want("the rest", f.do(site, "PUT", p, data[600:], header("Content-Range", "bytes 600-999/1000"), asJSON), 201, `"held":1000,"state":"staged"}`)
	f.want("all", ask(site, asJSON), 200, `"held":1000,"state":"staged"}`)

	empty := contenttest.Fingerprint(nil).String()
	f.want("an empty file", f.do(site, "PUT", "/v1/~/staging/"+empty, nil, header("Content-Range", "bytes */0")), 200, "0\n")
	f.want("and sending it", f.do(site, "PUT", "/v1/~/staging/"+empty, nil), 201, "staged\n")
}

// The last byte can arrive just as the server stops, before it has checked the
// file. The client is then told that everything is held, and sends nothing.
func TestResumeWithNothingLeft(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(5000)
	fp := contenttest.Fingerprint(data)
	broken := io.MultiReader(bytes.NewReader(data), errReader{})
	if _, _, err := f.storage.Content.Write(ctx, site, fp, 0, broken); err == nil {
		t.Fatal("the upload was not interrupted")
	}
	f.want("progress", f.do(site, "GET", staging(data), nil), 200, "5000\n")
	f.want("finish", f.do(site, "PUT", staging(data), nil), 201, "staged\n")
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection lost") }

func TestEmptyFile(t *testing.T) {
	f := newFixture(t)
	f.want("progress", f.do(site, "GET", staging(nil), nil), 200, "0\n")
	f.want("upload", f.do(site, "PUT", staging(nil), nil), 201, "staged\n")
	f.want("publish", f.do(site, "POST", staging(nil)+"/publish?channel=isp/logs", nil), 201, "sha256-")
}

func TestUploadRefusals(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(1000)
	p := staging(data)
	wrong := append([]byte("x"), data[1:]...)
	f.want("content does not match", f.do(site, "PUT", p, wrong), 422, "does not match")
	f.want("too short", f.do(site, "PUT", p, data[1:]), 400, "Content-Length")
	f.want("too long", f.do(site, "PUT", p, append(data, 'x')), 400, "Content-Length")
	f.want("nothing sent", f.do(site, "PUT", p, nil), 400, "Content-Length")
	f.want("bad name", f.do(site, "PUT", p+"?name=../x", data), 400, "name")
	f.want("bad algorithm", f.do(site, "PUT", "/v1/~/staging/md5-abc-3", data), 400, "use sha256")
	f.want("length unknown", f.do(site, "PUT", p, data, func(r *http.Request) { r.ContentLength = -1 }), 411, "Content-Length")
	for _, h := range []string{"bytes 1-998/1000", "bytes 0-999/1001", "bytes 5-999/1000", "bytes */1000", "bytes -1-999/1000", "bytes 0-999/99999999999999999999", "x"} {
		f.want(h, f.do(site, "PUT", p, data, header("Content-Range", h)), 400, "Content-Range")
	}
	f.want("not a publisher", f.do("billing/reader", "PUT", p, data), 403, "publisher")
	f.want("not a publisher, listing", f.do("billing/reader", "GET", "/v1/~/staging", nil), 403, "publisher")
	f.want("not a publisher, asking", f.do("billing/reader", "GET", p, nil), 403, "publisher")

	f.storage.Settings.MaxFile = 999
	f.want("over the limit", f.do(site, "PUT", p, data), 413, "999 bytes")
	f.storage.Settings.MaxFile = 1000
	f.storage.Settings.MinFree = 1
	f.want("no space", f.do(site, "PUT", p, data), 507, "space")
	f.storage.Settings.MinFree = 0
	f.want("nothing was kept", f.do(site, "GET", "/v1/~/staging", nil), 200, nothing)
	f.want("at the limit", f.do(site, "PUT", p, data), 201, "staged")
}

// A file that will be refused, or is not needed, should not be sent.
func TestDecisionComesBeforeContent(t *testing.T) {
	f := newFixture(t)
	held := contenttest.Data(1000)
	f.stage(site, held, "")
	for _, c := range []struct {
		as, path string
		status   int
	}{
		{site, staging(held), 200},
		{"billing/reader", staging(held), 403},
		{"", staging(held), 401},
		{site, "/v1/~/staging/sha256-x-1000", 400},
	} {
		sent := &countingReader{}
		r, _ := http.NewRequest("PUT", f.server.URL+c.path, sent)
		r.ContentLength = 1000
		r.Header.Set("Expect", "100-continue")
		if c.as != "" {
			r.SetBasicAuth(c.as, f.secrets[c.as])
		}
		client := &http.Client{Transport: &http.Transport{ExpectContinueTimeout: 10 * time.Second}}
		resp, err := client.Do(r)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		client.CloseIdleConnections()
		if resp.StatusCode != c.status || sent.n != 0 {
			t.Errorf("%s as %q: got %d after sending %d bytes, want %d and none", c.path, c.as, resp.StatusCode, sent.n, c.status)
		}
	}
}

type countingReader struct{ n int }

func (c *countingReader) Read(p []byte) (int, error) { c.n += len(p); return len(p), nil }

func TestPublishRefusals(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(1000)
	p := staging(data) + "/publish"
	f.want("not staged", f.do(site, "POST", p+"?channel=isp/logs", nil), 404, "not in staging")
	f.stage(site, data, "")
	f.want("no channel", f.do(site, "POST", p, nil), 400, "say which channel")
	f.want("malformed channel", f.do(site, "POST", p+"?channel=logs", nil), 400, "{group}/{channel}")
	f.want("malformed publisher", f.do(site, "POST", p+"?channel=isp/logs:", nil), 400, "{publisher}")
	f.want("same channel twice", f.do(site, "POST", p+"?channel=isp/logs&channel=isp/logs", nil), 400, "twice")
	f.want("unknown channel", f.do(site, "POST", p+"?channel=isp/x", nil), 404, "isp/x")
	f.want("must choose a publisher", f.do(site, "POST", p+"?channel=billing/usage", nil), 400, "several publisher records")
	f.want("bad name", f.do(site, "POST", p+"?channel=isp/logs&name=a/b", nil), 400, "name")
	f.want("not text", f.do(site, "POST", p+"?channel=isp/logs", []byte{0xff}), 400, "UTF-8")
	f.want("long description", f.do(site, "POST", p+"?channel=isp/logs", bytes.Repeat([]byte("é"), 1001)), 400, "1000 characters")
	f.want("very long description", f.do(site, "POST", p+"?channel=isp/logs", bytes.Repeat([]byte("😀"), 5000)), 400, "1000 characters")
	f.want("longest description", f.do(site, "POST", p+"?channel=isp/logs", bytes.Repeat([]byte("😀"), 1000)), 201, "isp/logs")
	f.stage("isp/colleague", contenttest.Data(9), "")
	other := contenttest.Data(1000)
	f.stage("isp/colleague", other, "")
	f.want("one channel not allowed", f.do("isp/colleague", "POST", staging(other)+"/publish?channel=isp/logs&channel=billing/usage", nil), 403, "billing/usage")
	f.want("so still staged", f.do("isp/colleague", "GET", "/v1/~/staging", nil), 200, staging(other)[len("/v1/~/staging/"):]+"\t1000\tstaged\t")
}

func TestDiscard(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(1000)
	f.want("nothing there", f.do(site, "DELETE", staging(data), nil), 404, "")
	f.stage(site, data, "")
	f.want("someone else's", f.do("isp/colleague", "DELETE", staging(data), nil), 404, "")
	f.want("discard", f.do(site, "DELETE", staging(data), nil), 204, nothing)
	if _, _, err := f.storage.Content.Write(ctx, site, contenttest.Fingerprint(data), 0, bytes.NewReader(data[:5])); err == nil {
		t.Fatal("not partial")
	}
	f.want("discard a partial upload", f.do(site, "DELETE", staging(data), nil), 204, "")
	f.want("all gone", f.do(site, "DELETE", staging(data), nil), 404, "")
}

// A tenant must not learn what another has.
func TestShortcutStaysWithinGroup(t *testing.T) {
	f := newFixture(t)
	data := contenttest.Data(1000)
	f.stage(site, data, "")
	f.want("colleague asks", f.do("isp/colleague", "GET", staging(data), nil), 200, "1000\n")
	f.want("colleague uploads", f.do("isp/colleague", "PUT", staging(data), data), 200, "already held\n")
	f.want("another tenant asks", f.do("billing/sender", "GET", staging(data), nil), 200, "0\n")
	f.want("another tenant uploads", f.do("billing/sender", "PUT", staging(data), data), 201, "staged\n")
}

func TestIdentity(t *testing.T) {
	f := newFixture(t)
	const p = "/v1/~/staging"
	as := func(user, secret string) func(*http.Request) {
		return func(r *http.Request) { r.SetBasicAuth(user, secret) }
	}
	if r := f.want("nobody", f.do("", "GET", p, nil), 401, "say who you are"); r.Header.Get("WWW-Authenticate") == "" {
		t.Error("no WWW-Authenticate header")
	}
	wrong := f.want("wrong secret", f.do("", "GET", p, nil, as(site, "x")), 401, "unknown account or wrong secret")
	for what, o := range map[string]func(*http.Request){
		"another's secret": as(site, f.secrets["isp/colleague"]),
		"unknown account":  as("isp/nobody", f.secrets[site]),
		"malformed name":   as("site", f.secrets[site]),
		"empty":            as("", ""),
	} {
		if r := f.do("", "GET", p, nil, o); r.StatusCode != 401 || r.text != wrong.text {
			t.Errorf("%s: got %d %q; it should look the same as a wrong secret", what, r.StatusCode, r.text)
		}
	}
	if s := f.log.String(); strings.Contains(s, "panama_") || strings.Contains(s, "aXNwL") { // which is "isp/" as Basic sends it
		t.Error("the log contains a secret")
	}
	if !strings.HasPrefix(f.secrets[site], "panama_") || len(f.secrets[site]) < 30 {
		t.Errorf("secret %q is not of the expected form", f.secrets[site])
	}
}

func TestSecretsNeedATrustedNetwork(t *testing.T) {
	f := newFixture(t)
	f.api.Trusted = []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("fd00::/8")}
	h := f.api.Handler(api.Management, api.NoCertificates)
	for remote, want := range map[string]int{
		"127.0.0.1:5": 200, "[::1]:5": 200, "10.1.2.3:5": 200, "[::ffff:10.1.2.3]:5": 200, "[fd00::1]:5": 200,
		"10.2.0.1:5": 401, "192.0.2.1:5": 401, "[2001:db8::1]:5": 401, "[::ffff:192.0.2.1]:5": 401, "": 401,
	} {
		r := httptest.NewRequest("GET", "/v1/~/staging", nil)
		r.RemoteAddr = remote
		r.SetBasicAuth(site, f.secrets[site])
		r.Header.Set("X-Forwarded-For", "127.0.0.1") // must make no difference
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("from %q: got %d %s, want %d", remote, w.Code, w.Body, want)
		}
	}
	// This machine, by addresses of its own.
	for _, c := range []struct {
		from, to string
		want     int
	}{{"192.0.2.1:5", "192.0.2.1:8480", 200}, {"[2001:db8::1]:5", "[2001:db8::1]:8480", 200}, {"[::ffff:192.0.2.1]:5", "192.0.2.1:8480", 200}, {"192.0.2.2:5", "192.0.2.1:8480", 401}, {"", "192.0.2.1:8480", 401}} {
		to, err := net.ResolveTCPAddr("tcp", c.to)
		f.must(err)
		r := httptest.NewRequest("GET", "/v1/~/staging", nil).WithContext(context.WithValue(ctx, http.LocalAddrContextKey, net.Addr(to)))
		r.RemoteAddr = c.from
		r.SetBasicAuth(site, f.secrets[site])
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code != c.want {
			t.Errorf("from %q to %q: got %d %s, want %d", c.from, c.to, w.Code, w.Body, c.want)
		}
	}
}

func TestJSON(t *testing.T) {
	f := newFixture(t)
	accept := header("Accept", "application/json")
	data := contenttest.Data(10)
	decode := func(r response, v any) {
		t.Helper()
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("Content-Type is %s", ct)
		}
		if err := json.Unmarshal([]byte(r.text), v); err != nil {
			t.Errorf("%v in %q", err, r.text)
		}
	}
	var e struct{ Code, Message, Field string }
	decode(f.want("error", f.do(site, "GET", "/v1/~/staging/x", nil, accept), 400, ""), &e)
	if e.Code != "bad_request" || e.Field != "fingerprint" || e.Message == "" {
		t.Errorf("error is %+v", e)
	}
	f.want("empty listing", f.do(site, "GET", "/v1/~/staging", nil, accept), 200, `"items":[]`)
	f.stage(site, data, "x")
	var l struct {
		Items []struct {
			Fingerprint, Name, State, Updated string
			Held                              int64
		}
	}
	decode(f.do(site, "GET", "/v1/~/staging", nil, accept), &l)
	if len(l.Items) != 1 || l.Items[0].Held != 10 || l.Items[0].State != "staged" || l.Items[0].Name != "x" {
		t.Errorf("listing is %+v", l)
	}
	if at, err := time.Parse(time.RFC3339, l.Items[0].Updated); err != nil || time.Since(at) > time.Minute {
		t.Errorf("updated is %q", l.Items[0].Updated)
	}
	var p []struct{ Channel, Message, Name string }
	decode(f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil, accept), &p)
	if len(p) != 1 || p[0].Channel != "isp/logs" || p[0].Name != "x" || p[0].Message == "" {
		t.Errorf("published is %+v", p)
	}
}

func TestUnknownAddresses(t *testing.T) {
	f := newFixture(t)
	for _, p := range []string{"/", "/v1", "/v1/", "/v2/~/staging", "/v1/~/", "/v1/~/x", "/v1/-/x", "/v1/isp/-/x", "/v1/isp/logs/x"} {
		f.want(p, f.do(site, "GET", p, nil), 404, "")
	}
	f.want("wrong method", f.do(site, "PATCH", "/v1/~/staging", nil), 405, "")
}

// An internal failure is logged, but its details are not given away.
func TestInternalFailure(t *testing.T) {
	f := newFixture(t)
	f.storage.Catalogue.Close()
	r := f.want("broken", f.do(site, "GET", "/v1/~/staging", nil), 500, "something went wrong")
	if strings.Contains(r.text, "sql") || !strings.Contains(f.log.String(), "closed") {
		t.Errorf("told the client %q, and the log %q", r.text, f.log.String())
	}
}

// A client that goes quiet must not hold a connection for ever.
func TestStalledUpload(t *testing.T) {
	f := newFixture(t)
	f.api.IdleTimeout = 200 * time.Millisecond
	s := httptest.NewServer(f.api.Handler(api.Management, api.NoCertificates))
	defer s.Close()
	data := contenttest.Data(1000)
	t.Run("refused", func(t *testing.T) { stall(t, s.URL+staging(data), data[:400], 401) })
	t.Run("accepted", func(t *testing.T) { stall(t, s.URL+staging(data), data[:400], 400, site, f.secrets[site]) })
	f.want("what arrived is kept", f.do(site, "GET", staging(data), nil), 200, "400\n")
}

// stall promises 1,000 bytes, sends some, and waits for an answer.
func stall(t *testing.T, url string, some []byte, status int, credentials ...string) {
	reader, writer := io.Pipe()
	go writer.Write(some) // and then nothing
	timeout := time.AfterFunc(10*time.Second, func() { writer.CloseWithError(errors.New("no answer")) })
	defer timeout.Stop()
	r, _ := http.NewRequest("PUT", url, reader)
	r.ContentLength = 1000
	if len(credentials) == 2 {
		r.SetBasicAuth(credentials[0], credentials[1])
	}
	start := time.Now()
	resp, err := http.DefaultClient.Do(r)
	writer.Close()
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if d := time.Since(start); d > 5*time.Second || resp.StatusCode != status {
		t.Errorf("got %d after %v, want %d", resp.StatusCode, d, status)
	}
}
