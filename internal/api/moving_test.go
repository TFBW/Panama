package api_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestMovingAChannel(t *testing.T) {
	from, to := withAdmin(t), withAdmin(t)
	first := from.send([]byte("collected"), "a")
	from.want("fetch", from.do(reader, "GET", archive+"/"+first+"/content", nil), 200, "")
	from.want("acknowledge", from.do(reader, "POST", archive+"/"+first+"/ack?fingerprint="+strings.TrimPrefix(staging([]byte("collected")), "/v1/~/staging/"), nil), 200, "")
	big := []byte(strings.Repeat("waiting", 1000))
	second := from.send(big, "b")
	get := func(options string) string {
		t.Helper()
		return from.want("dump", from.do(admin, "GET", "/v1/isp/logs/dump"+options, nil), 200, `"panama_channel_dump":1`).text
	}
	count := func(text, key string) int {
		t.Helper()
		var d map[string]any
		from.must(json.Unmarshal([]byte(text), &d))
		l, _ := d[key].([]any)
		return len(l)
	}
	for options, n := range map[string]int{"": 1, "?messages=owed": 1, "?messages=all": 2, "?messages=none": 0} {
		if got := count(get(options), "messages"); got != n {
			t.Errorf("%s: %d messages, want %d", options, got, n)
		}
	}
	if d := get(""); strings.Contains(d, "credentials") || strings.Contains(d, "hash") {
		t.Errorf("credentials that nobody asked for: %s", d)
	}
	d := get("?credentials=true")
	if n := count(d, "credentials"); n != 3 {
		t.Errorf("%d credentials, want 3", n)
	}

	restore := "/v1/-/channels/restore"
	as := restore + "?as=isp/moved"
	result := `{"channel":"isp/moved","groups_created":[],"accounts_created":[],"accounts_existing":["billing/reader","isp/colleague","isp/site"],"messages":1,"messages_owed":1,"files_missing":1,"bytes_missing":7000}`
	to.has("rehearse", to.want("rehearse", to.post(admin, as+"&dry_run=true", d), 200, ""), result)
	to.want("afterwards", to.do(admin, "GET", "/v1/isp/moved", nil), 404, "")
	to.has("restore", to.want("restore", to.post(admin, as, d), 201, ""), result)
	to.want("again", to.post(admin, as, d), 409, "")
	to.want("over another", to.post(admin, restore, d), 409, "")

	// The file is missing until it is supplied.
	message := "/v1/isp/moved/messages/" + second
	pending := "/v1/isp/moved/subscriptions/archive/messages"
	to.has("message", to.want("message", to.do(admin, "GET", message, nil), 200, ""), `{"content_available":false,"content_missing":true}`)
	to.want("list", to.do(reader, "GET", pending, nil), 200, second)
	to.want("fetch", to.do(reader, "GET", pending+"/"+second+"/content", nil), 503, "")
	to.want("read", to.do(admin, "GET", message+"/content", nil), 503, "")
	source := "/v1/isp/logs/messages/" + second + "/content"
	content := from.want("read", from.do(admin, "GET", source, nil), 200, "").text
	from.want("part of it", from.do(admin, "GET", source, nil, header("Range", "bytes=0-6")), 206, "waiting")
	to.want("too short", to.do(admin, "PUT", message+"/content", []byte("x")), 400, "the file has 7000 bytes, and not 1")
	to.want("something else", to.do(admin, "PUT", message+"/content", []byte(strings.Repeat("writing", 1000))), 422, "")
	to.want("still missing", to.do(reader, "GET", pending+"/"+second+"/content", nil), 503, "")
	to.want("supply", to.do(admin, "PUT", message+"/content", []byte(content)), 204, nothing)
	to.want("again", to.do(admin, "PUT", message+"/content", []byte(content)), 409, "")
	to.has("message", to.do(admin, "GET", message, nil), `{"content_available":true,"content_missing":false}`)
	to.want("fetch", to.do(reader, "GET", pending+"/"+second+"/content", nil), 200, string(big))

	// Content that is gone.
	from.want("read", from.do(admin, "GET", "/v1/isp/logs/messages/"+first+"/content", nil), 200, "collected") // kept for min_days
	from.want("withdraw", from.post(admin, "/v1/isp/logs/messages/"+first+"/withdraw", `{"reason":"x"}`), 200, "")
	from.want("read", from.do(admin, "GET", "/v1/isp/logs/messages/"+first+"/content", nil), 410, "no longer kept")
	from.want("supply", from.do(admin, "PUT", "/v1/isp/logs/messages/"+first+"/content", []byte("collected")), 410, "no longer kept")

	// All of it is on record.
	for _, w := range []string{`"channel.dumped"`, `"credentials":true`, `"message.read"`} {
		from.want("audit", from.do(admin, "GET", "/v1/-/audit", nil), 200, w)
	}
	for _, w := range []string{`"channel.restored"`, `"message.supplied"`} {
		to.want("audit", to.do(admin, "GET", "/v1/-/audit", nil), 200, w)
	}
	if strings.Contains(to.log.String(), "level=ERROR") {
		t.Error(to.log.String())
	}
}

func TestMovingRefusals(t *testing.T) {
	f, _ := withManager(t)
	id := f.send([]byte("x"), "x")
	d := f.want("dump", f.do(admin, "GET", "/v1/isp/logs/dump", nil), 200, "").text
	for _, who := range []string{manager, site, reader} {
		f.want("dump", f.do(who, "GET", "/v1/isp/logs/dump", nil), 403, "administrator")
		f.want("restore", f.post(who, "/v1/-/channels/restore?as=isp/new", d), 403, "administrator")
		f.want("read", f.do(who, "GET", messages+"/"+id+"/content", nil), 403, "administrator")
		f.want("supply", f.do(who, "PUT", messages+"/"+id+"/content", []byte("x")), 403, "administrator")
	}
	f.want("no channel", f.do(admin, "GET", "/v1/isp/x/dump", nil), 404, "")
	f.want("no message", f.do(admin, "GET", messages+"/x/content", nil), 404, "")
	f.want("which", f.do(admin, "GET", "/v1/isp/logs/dump?messages=some", nil), 400, "all, owed or none")
	f.want("credentials", f.do(admin, "GET", "/v1/isp/logs/dump?credentials=maybe", nil), 400, "true or false")

	restore := "/v1/-/channels/restore?as=isp/new"
	f.want("a form", f.do(admin, "POST", restore, []byte(d), header("Content-Type", "text/plain")), 400, "application/json")
	f.want("a name", f.post(admin, "/v1/-/channels/restore?as=new", d), 400, "{group}/{channel}")
	f.want("a publisher", f.post(admin, "/v1/-/channels/restore?as=isp/new:p", d), 400, "{group}/{channel}")
	f.want("dry run", f.post(admin, restore+"&dry_run=perhaps", d), 400, "true or false")
	f.want("not JSON", f.post(admin, restore, "hello"), 400, "not a dump")
	f.want("cut short", f.post(admin, restore, d[:len(d)/2]), 400, "not a dump")
	f.want("something else", f.post(admin, restore, `{}`), 400, "")
	f.want("more", f.post(admin, restore, d+"{}"), 400, "after the dump")
	f.want("a new field", f.post(admin, restore, strings.Replace(d, `{`, `{"new":1,`, 1)), 400, "new")
	f.want("a later version", f.post(admin, restore, strings.Replace(d, `"panama_channel_dump":1`, `"panama_channel_dump":2`, 1)), 400, "")
	// The messages are here already, so only the records can be copied.
	f.want("a copy", f.post(admin, restore, d), 409, "message "+id)
	f.want("what is left", f.do(admin, "GET", "/v1/isp/new", nil), 404, "")
	d = f.want("dump", f.do(admin, "GET", "/v1/isp/logs/dump?messages=none", nil), 200, "").text
	f.want("a copy of the records", f.post(admin, restore, d), 201, "")
}

// A dump is much larger than any other request.
func TestLargeDump(t *testing.T) {
	f := withAdmin(t)
	d := f.want("dump", f.do(admin, "GET", "/v1/isp/logs/dump", nil), 200, "").text
	var notes []string
	for i := range 20000 {
		notes = append(notes, fmt.Sprintf(`{"at":"2026-01-02T03:04:05Z","author":"it/admin","text":"note %d, which goes on a bit so as to take up some space: %s"}`, i, strings.Repeat("x", 100)))
	}
	i := strings.Index(d, `"notes":[`) + len(`"notes":[`)
	more := strings.Join(notes, ",")
	if d[i] != ']' {
		more += ","
	}
	f.want("restore", f.post(admin, "/v1/-/channels/restore?as=isp/large", d[:i]+more+d[i:]), 201, "")
}
