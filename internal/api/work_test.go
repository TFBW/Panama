package api_test

import (
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/content/contenttest"
)

const (
	jobs = "/v1/isp/logs/subscriptions/jobs"
)

func withQueue(t *testing.T) *fixture {
	f := withAdmin(t)
	f.want("queue", f.post(admin, "/v1/isp/logs/subscriptions",
		`{"name":"jobs","purpose":"P","team":"T","accounts":["billing/reader","billing/sender"],"queue":true}`), 201, `"queue":true`)
	return f
}

// enqueue publishes a file and returns the message ID.
func (f *fixture) enqueue(data []byte, name string) string {
	f.Helper()
	f.stage(site, data, name)
	return strings.Split(f.want("publish", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil), 201, "").text, "\t")[1]
}

func TestWork(t *testing.T) {
	f := withQueue(t)
	json := header("Accept", "application/json")
	f.want("nothing yet", f.do(reader, "POST", jobs+"/claim", nil), 204, nothing)
	data := contenttest.Data(5000)
	id := f.enqueue(data, "scene.blend")

	r := f.want("claim", f.do(reader, "POST", jobs+"/claim?worker=node-7", nil), 200, "\tisp/logs/jobs\t"+id+"\t")
	fields := strings.Split(strings.TrimSuffix(r.text, "\n"), "\t")
	if len(fields) != 8 || fields[5] != reader || fields[6] != "node-7" || fields[7] != "scene.blend" {
		t.Errorf("claim gave %q", fields)
	}
	item := "/v1/~/work/" + fields[0]
	f.want("work area", f.do(reader, "GET", "/v1/~/work", nil), 200, r.text)
	f.want("work area in JSON", f.do(reader, "GET", "/v1/~/work", nil, json), 200, `"worker":"node-7","claims":1`)
	f.want("someone else's", f.do("billing/sender", "GET", "/v1/~/work", nil), 200, nothing)
	f.want("who has what", f.do("billing/sender", "GET", jobs+"/work", nil), 200, r.text)
	f.want("who has what, to an administrator", f.do(admin, "GET", jobs+"/work", nil, json), 200, `"account":"billing/reader"`)
	f.want("who has what, to anyone", f.do(site, "GET", jobs+"/work", nil), 403, "")
	f.has("backlog", f.do(site, "GET", jobs, nil), `{"pending_messages":1,"claimed_messages":1}`)

	got := f.want("fetch", f.do(reader, "GET", item+"/content", nil), 200, string(data))
	if got.Header.Get("Content-Disposition") != `attachment; filename="scene.blend"` {
		t.Errorf("headers are %v", got.Header)
	}
	f.want("fetch part", f.do(reader, "GET", item+"/content", nil, header("Range", "bytes=4000-")), 206, string(data[4000:]))
	f.want("fetch another's", f.do("billing/sender", "GET", item+"/content", nil), 404, "")

	// It is queued again, and the slow worker finds out.
	f.want("requeue", f.do("billing/sender", "POST", jobs+"/messages/"+id+"/requeue", nil), 204, nothing)
	f.want("too late", f.do(reader, "DELETE", item, nil), 404, "")
	r = f.want("claim again", f.do(reader, "POST", jobs+"/claim", nil, json), 200, `"claims":2`)
	if strings.Contains(r.text, `"worker"`) {
		t.Errorf("a worker that was not named: %s", r.text)
	}
	item = "/v1/~/work/" + strings.Split(f.want("work area", f.do(reader, "GET", "/v1/~/work", nil), 200, "\t-\tscene.blend").text, "\t")[0]
	f.want("wrong fingerprint", f.do(reader, "DELETE", item+"?fingerprint="+contenttest.Fingerprint(data[1:]).String(), nil), 422, "")
	f.want("no fingerprint", f.do(reader, "DELETE", item+"?fingerprint=", nil), 400, "fingerprint")
	f.want("done", f.do(reader, "DELETE", item+"?fingerprint="+contenttest.Fingerprint(data).String(), nil), 204, nothing)
	f.want("done again", f.do(reader, "DELETE", item, nil), 204, nothing)
	f.want("work area", f.do(reader, "GET", "/v1/~/work", nil), 200, nothing)
	f.want("nothing left", f.do(reader, "POST", jobs+"/claim", nil), 204, nothing)

	f.want("bad worker", f.do(reader, "POST", jobs+"/claim?worker=a+b", nil), 400, "worker")
	f.want("bad wait", f.do(reader, "POST", jobs+"/claim?wait=61", nil), 400, "wait")
	f.want("not a queue", f.do(reader, "POST", "/v1/isp/logs/subscriptions/archive/claim", nil), 409, "not a queue")
	f.want("not a subscriber", f.do(site, "POST", jobs+"/claim", nil), 403, "")
	f.want("fetch from the queue", f.do(reader, "GET", jobs+"/messages/"+id+"/content", nil), 409, "claimed first")
	f.want("requeue nothing", f.do(reader, "POST", jobs+"/messages/x/requeue", nil), 404, "")
}

func TestWaitForWork(t *testing.T) {
	f := withQueue(t)
	claim := func() <-chan response {
		c := make(chan response, 1)
		go func() { c <- f.do(reader, "POST", jobs+"/claim?wait=30", nil) }()
		time.Sleep(100 * time.Millisecond)
		return c
	}
	first, second := claim(), claim()
	id := f.enqueue([]byte("x"), "x")
	var r response
	select {
	case r = <-first:
		first = second
	case r = <-second:
	}
	f.want("one gets it", r, 200, id)
	select {
	case r := <-first:
		t.Errorf("both got something: %q", r.text)
	case <-time.After(200 * time.Millisecond):
	}
	// Requeueing wakes whoever is waiting, just as publishing does.
	f.want("requeue", f.do(admin, "POST", jobs+"/messages/"+id+"/requeue", nil), 204, nothing)
	f.want("then the other", <-first, 200, id)
}
