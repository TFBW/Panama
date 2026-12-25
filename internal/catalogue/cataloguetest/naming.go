package cataloguetest

import (
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func changeChannel(t *testing.T, c catalogue.Catalogue, ref model.ChannelRef, change func(*catalogue.Channel)) {
	t.Helper()
	ch, err := c.GetChannel(ctx, ref)
	want(t, "get channel", err, nil)
	change(&ch)
	want(t, "change channel", c.UpdateChannel(ctx, ch, by), nil)
}

func naming(t *testing.T, c catalogue.Catalogue) {
	to := catalogue.Target{Channel: logs}
	send := func(name string, channels ...model.ChannelRef) (catalogue.PublishRequest, []catalogue.Published, error) {
		t.Helper()
		fp := file()
		stage(t, c, site1, fp, name)
		r := request(site1, fp, channels...)
		p, err := c.Publish(ctx, r)
		return r, p.Messages, err
	}
	preview := func(name, w string, wantErr error) {
		t.Helper()
		if got, err := c.Preview(ctx, site1, to, name, now); got != w {
			t.Errorf("Preview(%s) = %q, %v; want %q", name, got, err, w)
		} else {
			want(t, "preview "+name, err, wantErr)
		}
	}
	published := func(w int64) {
		t.Helper()
		if ch, err := c.GetChannel(ctx, logs); err != nil || ch.Published != w {
			t.Errorf("%d were published, %v; want %d", ch.Published, err, w)
		}
	}
	_, _, err := send("first", logs)
	want(t, "publish", err, nil)
	changeChannel(t, c, logs, func(ch *catalogue.Channel) {
		ch.Naming = catalogue.Naming{Pattern: "[a-z]+", Template: "{publisher}-{seq}-{name}-{date}"}
		ch.Published = 99 // which is ignored
	})

	// Each channel has its own policy.
	preview("second", "sites-2-second-"+now.UTC().Format(time.DateOnly), nil)
	preview("second", "sites-2-second-"+now.UTC().Format(time.DateOnly), nil) // it used up nothing
	r, ms, err := send("second", logs, usage)
	want(t, "publish", err, nil)
	if len(ms) != 2 || ms[0].Name != "sites-2-second-"+now.UTC().Format(time.DateOnly) || ms[1].Name != "second" {
		t.Fatalf("published as %+v", ms)
	}
	if ps := pending(t, c, logsArchive); ps[1].Name != ms[0].Name {
		t.Errorf("collected as %q", ps[1].Name)
	}
	published(2)

	// Repeating it is recognised by the name that was supplied, however much
	// later.
	r.At = now.Add(30 * time.Hour)
	for _, name := range []string{"", "second"} {
		r.Name = name
		if p, err := c.Publish(ctx, r); err != nil || !p.Repeated || len(p.Messages) != 2 || p.Messages[0] != ms[0] || p.Messages[1] != ms[1] {
			t.Errorf("repeating it: %+v, %v", p, err)
		}
	}
	for _, name := range []string{"third", ms[0].Name} {
		r.Name = name
		_, err = c.Publish(ctx, r)
		want(t, "repeating it with another name", err, model.ErrPublishedDifferently)
	}
	published(2)

	// Refusal by one channel is refusal by all, and uses up no number.
	preview("Third", "", model.ErrName)
	r, _, err = send("Third", usage, logs)
	want(t, "a name that does not match", err, model.ErrName)
	_, _, err = send("", logs)
	want(t, "no name, so that the fingerprint is used", err, model.ErrName)
	if ps := pending(t, c, usageLoad); len(ps) != 1 {
		t.Errorf("%d arrived elsewhere", len(ps))
	}
	r.Name = "third" // it is still staged
	if p, err := c.Publish(ctx, r); err != nil || p.Messages[1].Name != "sites-3-third-"+now.UTC().Format(time.DateOnly) {
		t.Errorf("with another name: %+v, %v", p, err)
	}

	// Preview refuses whoever could not publish.
	_, err = c.Preview(ctx, loader, to, "x", now)
	want(t, "not a publisher", err, model.ErrNotPublisher)
	_, err = c.Preview(ctx, account("isp/nobody"), to, "x", now)
	want(t, "nobody", err, model.ErrNotFound)
	_, err = c.Preview(ctx, site1, catalogue.Target{Channel: channel("isp/x")}, "x", now)
	want(t, "no channel", err, model.ErrNotFound)
	_, err = c.Preview(ctx, site1, catalogue.Target{Channel: logs, Publisher: "x"}, "x", now)
	want(t, "no such publisher", err, model.ErrNotPublisher)
	preview("a/b", "", model.ErrInvalid)
	preview("", "", model.ErrInvalid)
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.Stage = catalogue.Closed })
	preview("x", "", model.ErrClosed)
}

func uniqueNames(t *testing.T, c catalogue.Catalogue) {
	send := func(name string, at time.Time) (string, error) {
		t.Helper()
		fp := file()
		stage(t, c, site1, fp, name)
		r := request(site1, fp, logs)
		r.At = at
		p, err := c.Publish(ctx, r)
		if err != nil {
			return "", err
		}
		return p.Messages[0].Message, nil
	}
	first, err := send("a", now)
	want(t, "first", err, nil)
	_, err = send("a", now)
	want(t, "while that is allowed", err, nil)
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.Naming.Unique = true })
	_, err = send("a", now)
	want(t, "the same name", err, model.ErrName)
	_, err = c.Preview(ctx, site1, catalogue.Target{Channel: logs}, "a", now)
	want(t, "preview of the same name", err, model.ErrName)
	b, err := send("b", now)
	want(t, "another", err, nil)
	changeChannel(t, c, usage, func(ch *catalogue.Channel) { ch.Naming.Unique = true })
	fp := file()
	stage(t, c, site1, fp, "a")
	publish(t, c, request(site1, fp, usage))
	_, err = send("c", now)
	want(t, "a name of its own", err, nil)
	fp = file()
	stage(t, c, site1, fp, "c")
	publish(t, c, request(site1, fp, usage))
	fp = file()
	stage(t, c, site1, fp, "d")
	publish(t, c, request(site1, fp, usage))
	_, err = send("d", now)
	want(t, "a name that another channel has", err, nil)

	// It counts for as long as it is on record, whether or not the file is
	// still there, but not once it was withdrawn.
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.MinDays = 0 })
	if _, ok, err := c.Reclaim(ctx, now, 500); !ok || err != nil {
		t.Fatalf("Reclaim = %v, %v", ok, err)
	}
	_, err = send("b", now)
	want(t, "the name of what was deleted", err, model.ErrName)
	want(t, "withdraw", c.Withdraw(ctx, site1, logs, b, because("x")), nil)
	_, err = send("b", now)
	want(t, "the name of what was withdrawn", err, nil)
	want(t, "withdraw one of two", c.Withdraw(ctx, site1, logs, first, because("x")), nil)
	_, err = send("a", now)
	want(t, "the other is still there", err, model.ErrName)

	// It is the final name that counts.
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.Naming.Template = "{date}" })
	_, err = send("x", now)
	want(t, "one a day", err, nil)
	_, err = send("y", now.Add(time.Minute))
	want(t, "another on the same day", err, model.ErrName)
	_, err = send("y", now.Add(day))
	want(t, "the next day", err, nil)
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.Naming.Template = "{seq}" })
	for range 3 {
		_, err = send("x", now)
		want(t, "numbered", err, nil)
	}
}

func largestFile(t *testing.T, c catalogue.Catalogue) {
	fp := file() // of 100 bytes
	stage(t, c, site1, fp, "")
	limit := int64(99)
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.MaxFile = &limit })
	_, err := c.Publish(ctx, request(site1, fp, usage, logs))
	want(t, "too large for one", err, model.ErrTooLarge)
	wantPending(t, c, usageLoad)
	more := int64(100)
	changeChannel(t, c, logs, func(ch *catalogue.Channel) { ch.MaxFile = &more })
	publish(t, c, request(site1, fp, usage, logs))
}
