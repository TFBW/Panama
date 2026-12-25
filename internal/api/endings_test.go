package api_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/TFBW/Panama/internal/content/contenttest"
	"github.com/TFBW/Panama/internal/metrics"
)

const messages = logsPath + "/messages"

func TestWithdrawing(t *testing.T) {
	f := withAdmin(t)
	f.api.Events = metrics.NewEvents()
	data := []byte("figures for the wrong month")
	id := f.send(data, "oops.csv")
	f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 200, "figures")
	path := messages + "/" + id
	reason := `{"reason":"Wrong month"}`

	f.want("nobody", f.post("", path+"/withdraw", reason), 401, "")
	f.want("a subscriber", f.post(reader, path+"/withdraw", reason), 403, "only the publisher")
	f.want("an outsider", f.post("billing/sender", path+"/withdraw", reason), 403, "only the publisher")
	f.want("without a reason", f.ask(site, path+"/withdraw", `{}`), 422, `"field":"reason"`)
	f.want("no such message", f.post(site, path+"x/withdraw", reason), 404, "")
	// Another account of the same publisher will do.
	r := f.want("withdraw", f.post("isp/colleague", path+"/withdraw", reason), 200, `"subscription":"archive","state":"cancelled","first_fetched":"2`)
	f.has("withdraw", r, `{"content_available":false,"withdrawn_by":"isp/colleague","withdrawal_reason":"Wrong month","name":"oops.csv"}`)
	f.want("again", f.post(site, path+"/withdraw", reason), 409, "already ended")
	f.want("list", f.do(reader, "GET", archive, nil), 200, nothing)
	f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 410, "cancelled")
	f.want("acknowledge", f.do(reader, "POST", archive+"/"+id+"/ack?fingerprint="+contenttest.Fingerprint(data).String(), nil), 410, "cancelled")
	f.want("notes", f.do(site, "GET", logsPath+"/notes", nil), 200, `"author":"isp/colleague","text":"Withdrew oops.csv (message `+id+`): Wrong month"`)
	f.want("metrics", f.do(site, "GET", "/v1/isp/-/metrics", nil), 200, `panama_messages_withdrawn_total{group="isp",channel="logs"} 1`)
	f.want("publish it again as it was", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil), 409, "withdrawn")
	f.stage(site, data, "right.csv")
	f.want("publish it anew", f.do(site, "POST", staging(data)+"/publish?channel=isp/logs", nil), 201, "right.csv")
}

func TestHistory(t *testing.T) {
	f := withAdmin(t)
	type page struct {
		Items []struct {
			Name        string
			Fingerprint *string
			Deliveries  []struct{ Subscription, State string }
		}
		Next *string
	}
	f.want("none", f.do(site, "GET", messages, nil), 200, `{"items":[],"next":null}`)
	for i := range 3 {
		f.send(fmt.Appendf(nil, "file %d", i), fmt.Sprintf("f%d", i))
	}
	var first, second page
	f.decode(f.want("first page", f.do(site, "GET", messages+"?limit=2", nil), 200, ""), &first)
	if len(first.Items) != 2 || first.Items[0].Name != "f2" || first.Next == nil || *first.Items[0].Fingerprint != contenttest.Fingerprint([]byte("file 2")).String() ||
		fmt.Sprint(first.Items[0].Deliveries) != "[{archive pending}]" {
		t.Fatalf("%+v", first)
	}
	f.decode(f.do(site, "GET", messages+"?limit=2&after="+*first.Next, nil), &second)
	if len(second.Items) != 1 || second.Items[0].Name != "f0" || second.Next != nil {
		t.Errorf("%+v", second)
	}
	f.want("bad page", f.do(site, "GET", messages+"?after=x", nil), 404, "")
	f.want("no such channel", f.do(site, "GET", logsPath+"x/messages", nil), 404, "")

	// Everybody can see what happened, but a fingerprint is nearly as good as
	// the file.
	one := messages + "/" + *first.Next
	for _, who := range []string{admin, site, "isp/colleague", reader} {
		f.want(who, f.do(who, "GET", one, nil), 200, `"fingerprint":"sha256-`)
	}
	for _, p := range []string{one, messages} {
		if r := f.want("an outsider", f.do("billing/sender", "GET", p, nil), 200, `"fingerprint":null`); strings.Contains(r.text, "sha256-") {
			t.Errorf("%s tells an outsider a fingerprint: %s", p, r.text)
		}
	}
	f.want("end the colleague's only role", f.post(admin, sitesPath+"/end", `{"reason":"x"}`), 200, "")
	f.want("a former publisher", f.do("isp/colleague", "GET", one, nil), 200, `"fingerprint":null`)
}

func TestEnding(t *testing.T) {
	f := withAdmin(t)
	id := f.send([]byte("x"), "x")
	reason := `{"reason":"No longer needed"}`

	f.want("a stranger", f.post(site, archivePath+"/end", reason), 403, "not a subscriber")
	f.want("without a reason", f.ask(reader, archivePath+"/end", `{"reason":" "}`), 422, `"field":"reason"`)
	r := f.want("end it", f.post(reader, archivePath+"/end", reason), 200, `"ended":"2`)
	f.has("end it", r, `{"pending_messages":0,"health":"current"}`)
	f.want("again", f.post(reader, archivePath+"/end", reason), 409, "already ended")
	for what, r := range map[string]response{
		"change":    f.patch(admin, archivePath, `"2"`, `{"team":"X"}`),
		"silence":   f.post(admin, archivePath+"/silence", `{"until":null,"note":"x"}`),
		"reconfirm": f.do(reader, "POST", archivePath+"/reconfirm", nil),
		"follow up": f.do(site, "GET", archivePath+"/follow-up", nil),
	} {
		f.want(what, r, 409, "already ended")
	}
	f.want("list", f.do(reader, "GET", archive, nil), 410, "has ended")
	f.want("fetch", f.do(reader, "GET", archive+"/"+id+"/content", nil), 410, "has ended")
	f.has("readers", f.do(site, "GET", logsPath, nil), `{"readers":0}`)
	f.want("it is still listed", f.do(site, "GET", logsPath+"/subscriptions", nil), 200, `"ended":"2`)
	f.want("nobody is affected any longer", f.do(site, "GET", logsPath+"/impact", nil), 200, `"subscriptions":[]`)
	f.want("why", f.do(site, "GET", archivePath+"/notes", nil), 200, `"author":"billing/reader","text":"Ended: No longer needed"`)

	f.want("its own account", f.post(site, sitesPath+"/end", reason), 403, "administrator")
	f.want("end the publisher", f.post(admin, sitesPath+"/end", reason), 200, `"ended":"2`)
	f.want("again", f.post(admin, sitesPath+"/end", reason), 409, "already ended")
	f.want("change", f.patch(admin, sitesPath, `"2"`, `{"team":"X"}`), 409, "already ended")
	f.stage(site, []byte("y"), "y") // it is still a publisher elsewhere
	f.want("publish", f.do(site, "POST", staging([]byte("y"))+"/publish?channel=isp/logs", nil), 410, "no longer a publisher")
	f.want("upload with no role left", f.do("isp/colleague", "PUT", staging([]byte("z")), []byte("z")), 403, "")
}

func TestStagesOfAChannel(t *testing.T) {
	f := withAdmin(t)
	version := 0
	set := func(patch string) {
		t.Helper()
		version++
		f.want(patch, f.patch(admin, logsPath, fmt.Sprintf(`"%d"`, version), patch), 200, "")
	}
	noticed := func(what string, r response, status int, want string) {
		t.Helper()
		f.want(what, r, status, "")
		if got := strings.Join(r.Header.Values("Panama-Notice"), "|"); got != want {
			t.Errorf("%s: the notice is %q, want %q", what, got, want)
		}
	}
	publish := func(name string, channels string) response {
		t.Helper()
		f.stage(site, []byte(name), name)
		return f.do(site, "POST", staging([]byte(name))+"/publish?channel="+channels, nil)
	}
	noticed("active", publish("one", "isp/logs"), 201, "")
	noticed("active", f.do(reader, "GET", archive, nil), 200, "")

	set(`{"stage":"deprecated","notice":"Use isp/logs2 – from July"}`)
	const deprecated = "isp/logs is deprecated. Use isp/logs2 ? from July"
	noticed("publish to it", publish("two", "isp/logs&channel=billing/usage:routine"), 201, deprecated)
	noticed("collect from it", f.do(reader, "GET", archive, nil), 200, deprecated)

	set(`{"stage":"closed","notice":""}`)
	f.want("publish", publish("three", "isp/logs"), 410, "is closed")
	noticed("collect", f.do(reader, "GET", archive, nil), 200, "isp/logs is closed.")
	f.want("a new subscription", f.post(admin, logsPath+"/subscriptions", `{"name":"n","purpose":"P","team":"T","accounts":["isp/site"]}`), 410, "is closed")

	set(`{"stage":"archived"}`)
	f.want("collect", f.do(reader, "GET", archive, nil), 410, "is archived")
	f.has("nothing is owed", f.do(site, "GET", archivePath, nil), `{"pending_messages":0,"missed_messages":0}`)
	f.want("history remains", f.do(site, "GET", messages, nil), 200, `"state":"cancelled"`)
	set(`{"stage":null}`)
	f.has("active again", f.do(site, "GET", logsPath, nil), `{"stage":"active"}`)
	for patch, field := range map[string]string{`{"stage":"x"}`: "stage", `{"stage":7}`: "stage", `{"notice":"a\nb"}`: "notice"} {
		f.want(patch, f.do(admin, "PATCH", logsPath, []byte(patch), header("Content-Type", "application/merge-patch+json"), header("If-Match", `"5"`), header("Accept", "application/json")), 422, `"field":"`+field+`"`)
	}
}
