package core

import (
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

func TestUsualInterval(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(offsets ...time.Duration) (ts []time.Time) {
		for _, o := range offsets {
			ts = append(ts, start.Add(o))
		}
		return ts
	}
	const h, m = time.Hour, time.Minute
	for _, c := range []struct {
		what string
		ts   []time.Time
		want time.Duration
	}{
		{"never", nil, 0},
		{"once", at(0), 0},
		{"too few to tell", at(0, h, 2*h), 0},
		{"regular", at(0, h, 2*h, 3*h), h},
		{"in any order", at(3*h, 0, 2*h, h), h},
		{"many files each time", at(0, m, 2*m, h, h+m, 2*h, 2*h+m, 3*h), 59 * m},
		{"one long gap", at(0, h, 2*h, 3*h, 4*h, 1000*h), h},
		{"all at once", at(0, 1, 2, 3, 4, 5), 0},
	} {
		if got := usualInterval(c.ts); got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}

func TestDescriptions(t *testing.T) {
	for d, want := range map[time.Duration]string{
		10 * time.Minute: "10 minutes", time.Hour: "hour", 90 * time.Minute: "hour", 2 * time.Hour: "2 hours",
		22 * time.Hour: "22 hours", 24 * time.Hour: "day", 46 * time.Hour: "day", 48 * time.Hour: "2 days", 7 * 24 * time.Hour: "7 days",
	} {
		if got := roughly(d); got != want {
			t.Errorf("roughly(%v) = %q, want %q", d, got, want)
		}
	}
	for n, want := range map[int64]string{0: "0 bytes", 999: "999 bytes", 1000: "1.0 kB", 99_400: "99.4 kB", 99_500: "100 kB", 999_499: "999 kB", 999_500: "1.0 MB", 5e15: "5.0 PB", 5e18: "5000 PB"} {
		if got := size(n); got != want {
			t.Errorf("size(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestDraft(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	ago := func(days int) time.Time { return now.AddDate(0, 0, -days) }
	logs := model.ChannelRef{Group: "isp", Channel: "logs"}
	f := FollowUp{
		Channel: catalogue.Channel{ChannelRef: logs, About: catalogue.About{Purpose: "Web server\nlogs"}},
		Subscription: catalogue.Subscription{
			SubscriptionRef: model.SubscriptionRef{ChannelRef: logs, Subscription: "billing"},
			About:           catalogue.About{Purpose: "To bill people", Team: "Billing"},
			Depends:         "The invoices",
			Created:         catalogue.Created{At: ago(400), By: "it/admin"},
			Retention:       catalogue.DefaultRetention,
			Backlog:         catalogue.Backlog{Messages: 12, Bytes: 34_500_000, Oldest: ago(10), Since: ago(10)},
			Activity:        catalogue.Activity{Acknowledged: ago(10), Misses: 1, Missed: ago(200)},
		},
		UsualInterval: 24 * time.Hour,
	}
	draft := f.draft(now)
	for _, want := range []string{
		"Subject: Does anyone still need the files from isp/logs?\n\n",
		`Billing collects files from isp/logs, as "billing"`,
		"- What the files are: Web server logs\n",
		"- What you use them for: To bill people\n",
		"- What depends on them: The invoices\n",
		"- Set up: Thursday 13 February 2025, by it/admin\n",
		"- Last collected: Tuesday 10 March 2026. Until then it was usually about every day\n",
		"12 files are waiting (34.5 MB), the oldest since Tuesday 10 March 2026. We will keep them until Tuesday 24 March 2026. After that, we start deleting them if we need the space.\n",
		"1 file has been deleted before anyone collected it, most recently on Sunday 1 September 2025.\n",
		"subscription isp/logs/billing.\n",
	} {
		if want = strings.Replace(want, "Sunday 1 September 2025", ago(200).Format(dayFormat), 1); !strings.Contains(draft, want) {
			t.Errorf("no %q in:\n%s", want, draft)
		}
	}

	if draft := f.draft(now.AddDate(0, 0, 5)); !strings.Contains(draft, "for as long as we promised") || strings.Contains(draft, "We will keep") {
		t.Errorf("after the time has come:\n%s", draft)
	}

	for days, want := range map[int]string{
		14: " Unless they are collected, we must start deleting them on Tuesday 24 March 2026.\n",
		20: " if we need the space. In any case, we must start deleting them on Monday 30 March 2026.\n",
	} {
		f.Subscription.Retention.MaxDays = &days
		if draft := f.draft(now); !strings.Contains(draft, want) {
			t.Errorf("no %q in:\n%s", want, draft)
		}
	}

	courtesy := f
	courtesy.Subscription.Courtesy, courtesy.Subscription.Depends, courtesy.Subscription.Backlog = true, "", catalogue.Backlog{}
	courtesy.Subscription.Activity = catalogue.Activity{Fetched: ago(10)}
	draft = courtesy.draft(now)
	for _, want := range []string{"still look at the files from isp/logs?\n\n", "- What you use them for: To bill people\n", "- Last looked: Tuesday 10 March 2026\n", "we do not keep any files for you", "subscription isp/logs/billing.\n"} {
		if !strings.Contains(draft, want) {
			t.Errorf("no %q in:\n%s", want, draft)
		}
	}
	for _, no := range []string{"collect", "waiting", "stop keeping"} {
		if strings.Contains(draft, no) {
			t.Errorf("there is %q in:\n%s", no, draft)
		}
	}
	courtesy.Subscription.Activity = catalogue.Activity{}
	if draft := courtesy.draft(now); !strings.Contains(draft, "- Last looked: never\n") {
		t.Errorf("before anybody looked:\n%s", draft)
	}

	f.Subscription.Activity, f.Subscription.Backlog, f.Subscription.Depends = catalogue.Activity{}, catalogue.Backlog{}, ""
	draft = f.draft(now)
	for _, want := range []string{"- Last collected: never\n", "Nothing is waiting"} {
		if !strings.Contains(draft, want) {
			t.Errorf("no %q in:\n%s", want, draft)
		}
	}
	for _, no := range []string{"depends", "deleted", "deleting", "0001"} {
		if strings.Contains(draft, no) {
			t.Errorf("there is %q in:\n%s", no, draft)
		}
	}
}
