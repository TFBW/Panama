package api_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/content"
	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/content/fsstore"
	"github.com/TFBW/Panama/internal/model"
)

const (
	reader  = "billing/reader"
	archive = "/v1/isp/logs/subscriptions/archive/messages"
)

// send publishes a file to isp/logs and returns the message ID.
func (f *fixture) send(data []byte, name string) string {
	f.Helper()
	f.stage(site, data, name)
	r := f.want("publish", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil), 201, "isp/logs\t")
	return strings.Split(r.text, "\t")[1]
}

func TestCollect(t *testing.T) {
	f := newFixture(t)
	f.want("nothing yet", f.do(reader, "GET", archive, nil), 200, nothing)
	data := contenttest.Data(3 << 20)
	fp := contenttest.Fingerprint(data).String()
	id := f.send(data, "frob.log")
	second := f.send([]byte("two"), "two.log")

	lines := strings.Split(f.do(reader, "GET", archive, nil).text, "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], id+"\t"+fp+"\t20") || !strings.HasSuffix(lines[0], "Z\tsites\tfrob.log") || !strings.HasPrefix(lines[1], second) {
		t.Fatalf("listing is %q", lines)
	}

	r := f.do(reader, "GET", archive+"/"+id+"/content", nil)
	if r.StatusCode != 200 || r.text != string(data) {
		t.Errorf("fetched %d bytes with status %d", len(r.text), r.StatusCode)
	}
	for h, want := range map[string]string{
		"Content-Type": "application/octet-stream", "Content-Disposition": `attachment; filename="frob.log"`,
		"X-Content-Type-Options": "nosniff", "Etag": `"` + fp + `"`, "Accept-Ranges": "bytes",
	} {
		if got := r.Header.Get(h); got != want {
			t.Errorf("%s is %q, want %q", h, got, want)
		}
	}
	r = f.do(reader, "GET", archive+"/"+id+"/content", nil, header("Range", "bytes=3000000-"))
	if r.StatusCode != 206 || r.text != string(data[3_000_000:]) {
		t.Errorf("resumed with %d bytes and status %d", len(r.text), r.StatusCode)
	}
	f.want("range beyond the end", f.do(reader, "GET", archive+"/"+id+"/content", nil, header("Range", "bytes=9999999-")), 416, "")

	ack := archive + "/" + id + "/ack?fingerprint="
	f.want("wrong fingerprint", f.do(reader, "POST", ack+contenttest.Fingerprint(nil).String(), nil), 422, "does not match")
	f.want("malformed fingerprint", f.do(reader, "POST", ack+"x", nil), 400, "fingerprint")
	f.want("still owed", f.do(reader, "GET", archive, nil), 200, id)
	for range 2 {
		f.want("acknowledge", f.do(reader, "POST", ack+fp, nil), 200, "acknowledged\n")
	}
	if l := f.do(reader, "GET", archive, nil); strings.Contains(l.text, id) || !strings.Contains(l.text, second) {
		t.Errorf("afterwards the listing is %q", l.text)
	}
}

func TestCollectRefusals(t *testing.T) {
	f := newFixture(t)
	data := []byte("secret figures")
	id := f.send(data, "x")
	fp := contenttest.Fingerprint(data).String()
	for _, as := range []string{site, "billing/sender"} { // even the publisher
		f.want("list as "+as, f.do(as, "GET", archive, nil), 403, "not a subscriber")
		f.want("fetch as "+as, f.do(as, "GET", archive+"/"+id+"/content", nil), 403, "not a subscriber")
		f.want("acknowledge as "+as, f.do(as, "POST", archive+"/"+id+"/ack?fingerprint="+fp, nil), 403, "not a subscriber")
	}
	f.want("list as nobody", f.do("", "GET", archive, nil), 401, "")
	f.want("through another channel", f.do(reader, "GET", "/v1/billing/usage/subscriptions/archive/messages/"+id+"/content", nil), 404, "")
	f.want("no such message", f.do(reader, "GET", archive+"/x/content", nil), 404, "")
	f.want("no such subscription", f.do(reader, "GET", "/v1/isp/logs/subscriptions/x/messages", nil), 404, "")
	f.want("no such channel", f.do(reader, "GET", "/v1/isp/x/subscriptions/x/messages", nil), 404, "")
	f.want("impossible name", f.do(reader, "GET", "/v1/isp/logs/subscriptions/~/messages", nil), 404, "")
	for _, w := range []string{"-1", "61", "x", "1.5"} {
		f.want("wait="+w, f.do(reader, "GET", archive+"?wait="+w, nil), 400, "wait must be")
	}
}

func TestCollectJSON(t *testing.T) {
	f := newFixture(t)
	accept := header("Accept", "application/json")
	if r := f.do(reader, "GET", archive, nil, accept); r.text != "[]\n" {
		t.Errorf("an empty listing is %q", r.text)
	}
	id := f.send([]byte("x"), "x")
	f.want("listing", f.do(reader, "GET", archive, nil, accept), 200, `[{"message":"`+id+`","fingerprint":"sha256-`)
	f.want("acknowledge", f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint([]byte("x")).String(), nil, accept), 200, `{"state":"acknowledged"}`)
}

func TestWait(t *testing.T) {
	f := newFixture(t)
	stopping := make(chan struct{})
	f.api.Stopping = stopping

	start := time.Now()
	f.want("nothing comes", f.do(reader, "GET", archive+"?wait=1", nil), 200, nothing)
	if d := time.Since(start); d < time.Second || d > 5*time.Second {
		t.Errorf("waited %v, want about 1s", d)
	}

	waiting := func() <-chan response {
		c := make(chan response, 1)
		go func() { c <- f.do(reader, "GET", archive+"?wait=60", nil) }()
		time.Sleep(200 * time.Millisecond) // let it settle down to wait
		return c
	}
	finish := func(what string, c <-chan response, text string) {
		t.Helper()
		select {
		case r := <-c:
			f.want(what, r, 200, text)
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: still waiting", what)
		}
	}
	c := waiting()
	id := f.send([]byte("x"), "x")
	finish("something comes", c, id)

	f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint([]byte("x")).String(), nil)
	c = waiting()
	close(stopping)
	finish("the server stops", c, nothing)
}

// If content has gone missing, that is damage, and must not be reported as
// though the message never existed.
func TestMissingContent(t *testing.T) {
	f := newFixture(t)
	id := f.send([]byte("x"), "x")
	err := f.storage.Content.(*fsstore.Store).Keys(ctx, time.Now().Add(time.Hour), func(k content.Key) error {
		return f.storage.Content.Delete(ctx, k)
	})
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	f.storage.Damaged = func(_ content.Key, fault error) { faults = append(faults, fault.Error()) }
	for range 2 {
		f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 503, "damaged or missing; uploading it again will repair it")
	}
	if len(faults) != 1 || faults[0] != "it is missing" {
		t.Errorf("the faults reported are %q", faults)
	}
	f.want("list", f.do(reader, "GET", archive, nil), 200, id)
	f.want("repair it", f.do(site, "PUT", staging([]byte("x")), []byte("x")), 201, "")
	f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 200, "x")
}

// Hanging up while waiting is what clients do. It is not a failure.
func TestHangingUpIsNotAFailure(t *testing.T) {
	f := newFixture(t)
	impatient, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	r, err := http.NewRequestWithContext(impatient, "GET", f.server.URL+archive+"?wait=30", nil)
	f.must(err)
	r.SetBasicAuth(reader, f.secrets[reader])
	if _, err := http.DefaultClient.Do(r); err == nil {
		t.Fatal("something arrived")
	}
	f.server.Close() // which waits for the request to end
	if log := f.log.String(); !strings.Contains(log, "status=499") || strings.Contains(log, "status=500") || strings.Contains(log, "ERROR") {
		t.Errorf("log is %s", log)
	}
}

// Collecting a file is evidence that somebody uses it. Merely asking how big it
// is must not count.
func TestHeadIsNotCollection(t *testing.T) {
	f := newFixture(t)
	id := f.send([]byte("x"), "x")
	if r := f.do(reader, "HEAD", archive+"/"+id+"/content", nil); r.StatusCode != 405 {
		t.Errorf("HEAD: %d", r.StatusCode)
	}
	ps, err := f.storage.Catalogue.Pending(ctx, account(reader), model.SubscriptionRef{ChannelRef: model.ChannelRef{Group: "isp", Channel: "logs"}, Subscription: "archive"}, "", 1)
	if err != nil || len(ps) != 1 || !ps[0].Fetched.IsZero() {
		t.Errorf("pending is %+v, %v", ps, err)
	}
}
