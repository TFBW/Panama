package catalogue

import (
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

var now = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

func ago(d time.Duration) time.Time { return now.Add(-d) }

func days(n int) *int { return &n }

func ptr(f float64) *float64 { return &f }

func TestHealth(t *testing.T) {
	fortnight := Retention{MinDays: 14}
	for _, c := range []struct {
		what string
		s    Subscription
		want Health
		late bool
	}{
		{"nothing owed, nobody ever seen", Subscription{Retention: fortnight}, Current, false},
		{"exactly half", Subscription{Retention: fortnight, Backlog: Backlog{Messages: 1, Oldest: ago(7 * day)}}, Current, false},
		{"over half", Subscription{Retention: fortnight, Backlog: Backlog{Messages: 1, Oldest: ago(7*day + 1)}}, Late, true},
		{"over its own limit", Subscription{Retention: Retention{MinDays: 14, AlertAfterDays: ptr(0.5)}, Backlog: Backlog{Messages: 1, Oldest: ago(13 * time.Hour)}}, Late, true},
		{"lost some", Subscription{Retention: fortnight, Activity: Activity{Missed: ago(day)}}, MissingData, false},
		{"lost some, and late", Subscription{Retention: fortnight, Activity: Activity{Missed: ago(day)}, Backlog: Backlog{Messages: 1, Oldest: ago(8 * day)}}, MissingData, true},
		{"back again", Subscription{Retention: fortnight, Activity: Activity{Missed: ago(day), Acknowledged: ago(1)}}, Current, false},
		{"lost some, and ended", Subscription{Retention: fortnight, Activity: Activity{Missed: ago(day)}, Ended: ago(1)}, Current, false},
		{"gone again", Subscription{Retention: fortnight, Activity: Activity{Missed: ago(1), Acknowledged: ago(day)}}, MissingData, false},
	} {
		if got := c.s.Health(now); got != c.want || c.s.Late(now) != c.late {
			t.Errorf("%s: %s, late %v", c.what, got, c.s.Late(now))
		}
	}
}

func TestOverdue(t *testing.T) {
	for _, c := range []struct {
		what string
		p    Publisher
		want bool
	}{
		{"nothing expected", Publisher{Created: Created{At: ago(900 * day)}}, false},
		{"in time", Publisher{ExpectedGapHours: ptr(24), LastPublished: ago(day)}, false},
		{"late", Publisher{ExpectedGapHours: ptr(24), LastPublished: ago(day + 1)}, true},
		{"late, but ended", Publisher{ExpectedGapHours: ptr(24), LastPublished: ago(day + 1), Ended: ago(1)}, false},
		{"late, but the channel is closed", Publisher{ExpectedGapHours: ptr(24), LastPublished: ago(day + 1), ChannelStage: Closed}, false},
		{"late, on a deprecated channel", Publisher{ExpectedGapHours: ptr(24), LastPublished: ago(day + 1), ChannelStage: Deprecated}, true},
		{"new, and quiet", Publisher{ExpectedGapHours: ptr(24), Created: Created{At: ago(time.Hour)}}, false},
		{"never started", Publisher{ExpectedGapHours: ptr(24), Created: Created{At: ago(2 * day)}}, true},
		{"old, and recent", Publisher{ExpectedGapHours: ptr(0.5), Created: Created{At: ago(900 * day)}, LastPublished: ago(time.Minute)}, false},
	} {
		if got := c.p.Overdue(now); got != c.want {
			t.Errorf("%s: %v", c.what, got)
		}
	}
}

func TestLimitsAreChecked(t *testing.T) {
	five := 5
	about := About{Purpose: "P", Team: "T"}
	channel := func(r Retention) error {
		return Channel{ChannelRef: model.ChannelRef{Group: "g", Channel: "c"}, About: about, Retention: r, Stage: Active}.Check()
	}
	publisher := func(hours float64) error {
		return Publisher{PublisherRef: model.PublisherRef{ChannelRef: model.ChannelRef{Group: "g", Channel: "c"}, Publisher: "p"}, About: about,
			Accounts: []model.AccountRef{{Group: "g", Account: "a"}}, ExpectedGapHours: &hours}.Check()
	}
	for what, c := range map[string]struct {
		err   error
		field string
	}{
		"usual":              {channel(DefaultRetention), ""},
		"longest":            {channel(Retention{MinDays: MaxRetentionDays, AlertAfterDays: ptr(MaxRetentionDays)}), ""},
		"no days":            {channel(Retention{MinDays: -1}), "retention.min_days"},
		"too many":           {channel(Retention{MinDays: MaxRetentionDays + 1}), "retention.min_days"},
		"both":               {channel(Retention{MinDays: 5, MaxDays: days(5)}), ""},
		"backwards":          {channel(Retention{MinDays: 5, MaxDays: days(4)}), "retention.max_days"},
		"too long":           {channel(Retention{MinDays: 5, MaxDays: days(MaxRetentionDays + 1)}), "retention.max_days"},
		"no alert":           {channel(Retention{MinDays: 1, AlertAfterDays: ptr(0)}), "retention.alert_after_days"},
		"alert after losses": {channel(Retention{MinDays: 1, AlertAfterDays: ptr(1.1)}), "retention.alert_after_days"},
		"no guarantee":       {channel(Retention{}), ""},
		"gone at once":       {channel(Retention{MaxDays: new(int)}), "retention.max_days"},
		"only a limit":       {channel(Retention{MaxDays: &five, AlertAfterDays: ptr(5)}), ""},
		"alert after limit":  {channel(Retention{MaxDays: &five, AlertAfterDays: ptr(5.1)}), "retention.alert_after_days"},
		"alert whenever":     {channel(Retention{AlertAfterDays: ptr(100.0)}), ""},
		"not a number":       {channel(Retention{MinDays: 1, AlertAfterDays: ptr(math.NaN())}), "retention.alert_after_days"},
		"gap":                {publisher(25), ""},
		"no gap":             {publisher(0), "expected_gap_hours"},
		"endless":            {publisher(math.Inf(1)), "expected_gap_hours"},
		"long":               {publisher(1e6), "expected_gap_hours"},
	} {
		var f *model.FieldError
		if got := ""; errors.As(c.err, &f) {
			got = f.Field
			if got != c.field {
				t.Errorf("%s: %v", what, c.err)
			}
		} else if c.err != nil || c.field != "" {
			t.Errorf("%s: %v", what, c.err)
		}
	}
	if d := (Retention{MinDays: MaxRetentionDays}).Min(); d <= 0 {
		t.Errorf("the longest retention overflows: %s", d)
	}
}

func TestLongValuesInNotes(t *testing.T) {
	old := Channel{About: About{Purpose: strings.Repeat("é", 5000), Title: "a\n\"b\""}, Content: strings.Repeat("x", 5000)}
	n := Channel{}.Change(old, Created{By: "x/y"}).Note
	if len(n.Text) > MaxNote || n.Check() != nil || strings.Contains(n.Text, "\n") || !strings.Contains(n.Text, "(and more)") {
		t.Errorf("%d bytes: %.200s", len(n.Text), n.Text)
	}
}

func TestLastSeen(t *testing.T) {
	at := func(n int64) time.Time { return time.Unix(n, 0) }
	for _, c := range []struct {
		a    Activity
		want time.Time
	}{
		{Activity{}, time.Time{}},
		{Activity{Seen: at(3), Fetched: at(1), Acknowledged: at(2)}, at(3)},
		{Activity{Seen: at(1), Fetched: at(3), Acknowledged: at(2)}, at(3)},
		{Activity{Acknowledged: at(2)}, at(2)}, // a crash lost the sighting
	} {
		if got := c.a.LastSeen(); !got.Equal(c.want) {
			t.Errorf("%+v: %v, want %v", c.a, got, c.want)
		}
	}
}

// Every setting that a change can touch must be in the note about it.
func TestChangeOfRetention(t *testing.T) {
	one := 1.0
	old := Channel{Retention: DefaultRetention}
	for want, r := range map[string]Retention{
		`Changed by x: minimum days was "14".`:      {MinDays: 15},
		`Changed by x: alert after days was empty.`: {MinDays: 14, AlertAfterDays: &one},
	} {
		if x := (Channel{Retention: r}).Change(old, Created{By: "x"}); x == nil || x.Note.Text != want {
			t.Errorf("%+v: %+v, want %q", r, x, want)
		}
	}
}

func TestFirstLoss(t *testing.T) {
	for _, c := range []struct {
		what           string
		r              Retention
		b              Backlog
		loss, deadline time.Time
	}{
		{"nothing owed", Retention{MinDays: 5, MaxDays: days(9)}, Backlog{}, time.Time{}, time.Time{}},
		{"no maximum", Retention{MinDays: 5}, Backlog{Oldest: ago(day), Since: ago(day)}, ago(-4 * day), time.Time{}},
		{"a maximum", Retention{MinDays: 5, MaxDays: days(9)}, Backlog{Oldest: ago(day), Since: ago(day)}, ago(-4 * day), ago(-8 * day)},
		{"queued again", Retention{MinDays: 5, MaxDays: days(9)}, Backlog{Oldest: ago(8 * day), Since: ago(day)}, ago(-day), ago(-day)},
		{"all claimed", Retention{MinDays: 5, MaxDays: days(9)}, Backlog{Oldest: ago(8 * day)}, ago(-day), ago(-day)},
		{"all claimed, and no maximum", Retention{MinDays: 5}, Backlog{Oldest: ago(8 * day)}, time.Time{}, time.Time{}},
	} {
		s := Subscription{Retention: c.r, Backlog: c.b}
		if !s.FirstLoss().Equal(c.loss) || !s.Deadline().Equal(c.deadline) {
			t.Errorf("%s: %v and %v, want %v and %v", c.what, s.FirstLoss(), s.Deadline(), c.loss, c.deadline)
		}
	}
}
