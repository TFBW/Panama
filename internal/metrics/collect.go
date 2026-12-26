package metrics

import (
	"context"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
)

// Events are what only the running server knows. They start from nothing each
// time it does, as counters may.
type Events struct {
	FetchedBytes      *Counter   // group, channel, subscription
	AckMismatches     *Counter   // group, channel, subscription
	StagingExpired    *Counter   // group, account
	AuthFailures      *Counter   // reason
	ReclaimedBytes    *Counter   // no labels
	IntegrityFailures *Counter   // no labels
	Requests          *Histogram // operation, code
}

// NewEvents returns Events with nothing counted.
func NewEvents() *Events {
	return &Events{
		FetchedBytes:      newCounter("panama_fetched_bytes", "Content sent to subscribers.", "group", "channel", "subscription"),
		AckMismatches:     newCounter("panama_ack_mismatches", "Acknowledgements refused because the fingerprint was wrong.", "group", "channel", "subscription"),
		StagingExpired:    newCounter("panama_staging_expired", "Files that were staged, and never published.", "group", "account"),
		AuthFailures:      newCounter("panama_auth_failures", "Requests that did not prove who they were from.", "reason"),
		ReclaimedBytes:    newCounter("panama_reclaimed_bytes", "Content removed to make room for more."),
		IntegrityFailures: newCounter("panama_integrity_failures", "Times that stored content turned out to be damaged."),
		Requests:          newHistogram("panama_http_request_duration_seconds", "How long requests took, including any waiting that the client asked for.", "operation", "code"),
	}
}

// Server is what to report about the server as a whole.
type Server struct {
	Version      string        // of Panama
	ClockJump    time.Duration // zero if all is well
	FreeBytes    int64
	FloorBytes   int64                // of free space, below which uploads are refused
	Certificates map[string]time.Time // when that of each port expires
}

// Records describes a group, or all of them. Accounts are left out of the
// description of one group.
func Records(ctx context.Context, c catalogue.Catalogue, group string, now time.Time) (catalogue.Statistics, []Family, error) {
	s, err := c.Statistics(ctx, group, now)
	if err != nil {
		return s, nil, err
	}
	yes := func(b bool) float64 {
		if b {
			return 1
		}
		return 0
	}
	var out []Family
	add := func(name, kind, help string, labels ...string) *Family {
		out = append(out, Family{Name: name, Type: kind, Help: help, Labels: labels})
		return &out[len(out)-1]
	}
	put := func(f *Family, v float64, values ...string) {
		suffix := ""
		if f.Type == "counter" {
			suffix = "_total"
		}
		f.Samples = append(f.Samples, Sample{Suffix: suffix, Values: values, Value: v})
	}
	at := func(f *Family, t time.Time, values ...string) {
		if !t.IsZero() { // zero would mean 1970
			put(f, float64(t.UnixMilli())/1000, values...)
		}
	}

	f := add("panama_channel_subscriptions", "gauge", "Subscriptions to the channel.", "group", "channel")
	for _, x := range s.Channels {
		put(f, float64(x.Readers), x.Group, x.Channel)
	}

	f = add("panama_messages_withdrawn", "counter", "Messages that were taken back, ever.", "group", "channel")
	for _, x := range s.Channels {
		put(f, float64(x.Withdrawals), x.Group, x.Channel)
	}

	publishers := func(name, kind, help string, fn func(*Family, catalogue.Publisher, []string)) {
		f := add(name, kind, help, "group", "channel", "publisher")
		for _, x := range s.Publishers {
			fn(f, x, []string{x.Group, x.Channel, x.Publisher})
		}
	}
	publishers("panama_messages_published", "counter", "Messages published, ever.", func(f *Family, x catalogue.Publisher, l []string) { put(f, float64(x.Messages), l...) })
	publishers("panama_published_bytes", "counter", "Size of all the messages published, ever.", func(f *Family, x catalogue.Publisher, l []string) { put(f, float64(x.Bytes), l...) })
	publishers("panama_publisher_last_publish_timestamp_seconds", "gauge", "When something was last published.", func(f *Family, x catalogue.Publisher, l []string) { at(f, x.LastPublished, l...) })
	publishers("panama_publisher_overdue", "gauge", "Whether nothing has been published for longer than expected.", func(f *Family, x catalogue.Publisher, l []string) { put(f, yes(x.Overdue(now)), l...) })

	subscriptions := func(name, kind, help string, fn func(*Family, catalogue.Subscription, []string)) {
		f := add(name, kind, help, "group", "channel", "subscription")
		for _, x := range s.Subscriptions {
			fn(f, x, []string{x.Group, x.Channel, x.Subscription})
		}
	}
	type sub = catalogue.Subscription
	value := func(fn func(sub) float64) func(*Family, sub, []string) {
		return func(f *Family, x sub, l []string) { put(f, fn(x), l...) }
	}
	when := func(fn func(sub) time.Time) func(*Family, sub, []string) {
		return func(f *Family, x sub, l []string) { at(f, fn(x), l...) }
	}
	subscriptions("panama_deliveries_acknowledged", "counter", "Messages acknowledged, ever.", value(func(x sub) float64 { return float64(x.Activity.Acknowledgements) }))
	subscriptions("panama_deliveries_missed", "counter", "Messages lost before they were collected, ever.", value(func(x sub) float64 { return float64(x.Activity.Misses) }))
	subscriptions("panama_subscription_pending_messages", "gauge", "Messages waiting, including those claimed.", value(func(x sub) float64 { return float64(x.Backlog.Messages) }))
	subscriptions("panama_subscription_pending_bytes", "gauge", "Size of the messages waiting.", value(func(x sub) float64 { return float64(x.Backlog.Bytes) }))
	subscriptions("panama_subscription_claimed_messages", "gauge", "Messages claimed from a queue and not finished.", value(func(x sub) float64 { return float64(x.Backlog.Claimed) }))
	subscriptions("panama_subscription_oldest_pending_timestamp_seconds", "gauge", "Since when the oldest message waiting has waited.", when(func(x sub) time.Time { return x.WaitingSince() }))
	subscriptions("panama_subscription_oldest_claimed_timestamp_seconds", "gauge", "When the oldest unfinished claim was made.", when(func(x sub) time.Time { return x.Backlog.OldestClaim }))
	subscriptions("panama_subscription_first_loss_timestamp_seconds", "gauge", "When the next message can be lost, if it is not collected.", when(sub.FirstLoss))
	subscriptions("panama_subscription_last_ack_timestamp_seconds", "gauge", "When a message was last acknowledged.", when(func(x sub) time.Time { return x.Activity.Acknowledged }))
	subscriptions("panama_subscription_last_seen_timestamp_seconds", "gauge", "When a subscriber last asked for anything.", when(func(x sub) time.Time { return x.Activity.LastSeen() }))
	subscriptions("panama_subscription_late", "gauge", "Whether a message has waited for too long.", value(func(x sub) float64 { return yes(x.Late(now)) }))
	subscriptions("panama_subscription_missing_data", "gauge", "Whether messages were lost, and nothing has been collected since.", value(func(x sub) float64 { return yes(x.Health(now) == catalogue.MissingData) }))
	subscriptions("panama_subscription_silenced", "gauge", "Whether alerts should be held back for now.", value(func(x sub) float64 { return yes(x.Silenced(now)) }))
	subscriptions("panama_subscription_review_due", "gauge", "Whether it is time to ask if the subscription is still needed.", value(func(x sub) float64 { return yes(x.ReviewDue(now)) }))

	if group != "" {
		return s, out, nil
	}
	f = add("panama_staging_files", "gauge", "Files staged and not published.", "group", "account")
	for _, x := range s.Staging {
		put(f, float64(x.Files), x.Account.Group, x.Account.Account)
	}
	f = add("panama_staging_bytes", "gauge", "Size of the files staged and not published.", "group", "account")
	for _, x := range s.Staging {
		put(f, float64(x.Bytes), x.Account.Group, x.Account.Account)
	}
	f = add("panama_staging_oldest_timestamp_seconds", "gauge", "When the oldest of the files staged and not published arrived.", "group", "account")
	for _, x := range s.Staging {
		at(f, x.Oldest, x.Account.Group, x.Account.Account)
	}
	f = add("panama_client_certificate_expiry_timestamp_seconds", "gauge", "When the latest of an account's certificates expires.", "group", "account")
	for _, x := range s.Certificates {
		at(f, x.Expires, x.Account.Group, x.Account.Account)
	}
	return s, out, nil
}

// All describes everything.
func All(ctx context.Context, c catalogue.Catalogue, e *Events, server Server, now time.Time) ([]Family, error) {
	s, out, err := Records(ctx, c, "", now)
	if err != nil {
		return nil, err
	}
	gauge := func(name, help string, v float64) {
		out = append(out, Family{Name: name, Type: "gauge", Help: help, Samples: []Sample{{Value: v}}})
	}
	out = append(out, Family{Name: "panama_build_info", Type: "gauge", Help: "Which version of Panama is running. Always 1.", Labels: []string{"version"},
		Samples: []Sample{{Values: []string{server.Version}, Value: 1}}})
	gauge("panama_storage_used_bytes", "Size of the content held. Each file counts once, however many need it.", float64(s.HeldBytes))
	gauge("panama_storage_free_bytes", "Free space on the disk that holds the content.", float64(server.FreeBytes))
	gauge("panama_clock_jump_seconds", "How far the clock is ahead of what the time ought to be, or if negative, behind. Zero if that is within reason, or an administrator accepted it.", server.ClockJump.Seconds())
	gauge("panama_storage_damaged_files", "Files that are damaged, and cannot be collected until they are uploaded again.", float64(s.Damaged))
	gauge("panama_storage_floor_bytes", "How much space must stay free. If an upload would leave less, and not enough can be reclaimed, it is refused.", float64(server.FloorBytes))
	out = append(out, Family{Name: "panama_storage_reclaimable_bytes", Type: "gauge", Labels: []string{"collected"},
		Help:    "Size of the content that can be removed if its space is needed, by whether everybody has collected it.",
		Samples: []Sample{{Values: []string{"yes"}, Value: float64(s.Reclaimable)}, {Values: []string{"no"}, Value: float64(s.ReclaimableAtLoss)}}})
	f := Family{Name: "panama_server_certificate_expiry_timestamp_seconds", Type: "gauge", Help: "When the certificate of a port expires.", Labels: []string{"port"}}
	for _, port := range []string{"transfer", "management"} {
		if t, ok := server.Certificates[port]; ok {
			f.Samples = append(f.Samples, Sample{Values: []string{port}, Value: float64(t.Unix())})
		}
	}
	return append(out, f, e.FetchedBytes.Family(""), e.AckMismatches.Family(""), e.StagingExpired.Family(""), e.AuthFailures.Family(""), e.ReclaimedBytes.Family(""), e.IntegrityFailures.Family(""), e.Requests.Family()), nil
}

// Group describes one group.
func Group(ctx context.Context, c catalogue.Catalogue, e *Events, group string, now time.Time) ([]Family, error) {
	_, out, err := Records(ctx, c, group, now)
	if err != nil {
		return nil, err
	}
	return append(out, e.FetchedBytes.Family(group), e.AckMismatches.Family(group)), nil
}
