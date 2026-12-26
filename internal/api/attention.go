package api

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
)

// expiryNotice is how long before a client's certificate expires to say so.
const expiryNotice = 30 * 24 * time.Hour

// These are the kinds of thing that need attention, the most urgent first.
var attentionKinds = []string{"clock_jumped", "files_damaged", "missing_data", "late", "overdue", "certificate_expiring", "no_readers", "review_due"}

type attentionJSON struct {
	Kind         string  `json:"kind"`
	Group        string  `json:"group,omitempty"`
	Channel      string  `json:"channel,omitempty"`
	Publisher    string  `json:"publisher,omitempty"`
	Subscription string  `json:"subscription,omitempty"`
	Account      string  `json:"account,omitempty"`
	Title        string  `json:"title,omitempty"`
	Team         string  `json:"team,omitempty"`
	Contact      string  `json:"contact,omitempty"`
	Since        *string `json:"since"`
	Deadline     *string `json:"deadline"`
	Files        int64   `json:"files,omitempty"`
	Silenced     *string `json:"silenced_until"`
}

// attention lists everything that somebody should look into. What is wrong is
// for the server to judge, so that every program says the same.
func (s *Server) attention(w http.ResponseWriter, r *http.Request, by caller) error {
	now := s.Storage.Now()
	group := r.URL.Query().Get("group")
	if group != "" {
		if _, err := s.Storage.Catalogue.GetGroup(r.Context(), group); err != nil {
			return err
		}
	}
	st, err := s.Storage.Catalogue.Statistics(r.Context(), group, now)
	if err != nil {
		return err
	}
	out := []attentionJSON{}
	about := func(kind, group, channel string, a catalogue.About, since time.Time) attentionJSON {
		return attentionJSON{Kind: kind, Group: group, Channel: channel, Title: a.Title, Team: a.Team, Contact: a.Contact, Since: stampOrNull(since)}
	}
	for _, x := range st.Subscriptions {
		if !x.Ended.IsZero() {
			continue
		}
		add := func(kind string, since, deadline time.Time, files int64) {
			a := about(kind, x.Group, x.Channel, x.About, since)
			a.Subscription, a.Deadline, a.Files = x.Subscription, stampOrNull(deadline), files
			if x.Silenced(now) {
				a.Silenced = stampOrNull(x.SilencedUntil)
			}
			out = append(out, a)
		}
		switch x.Health(now) {
		case catalogue.MissingData:
			add("missing_data", x.Activity.Missed, x.FirstLoss(), x.Backlog.Messages)
		case catalogue.Late:
			add("late", x.WaitingSince(), x.FirstLoss(), x.Backlog.Messages)
		}
		if x.ReviewDue(now) {
			add("review_due", x.ReviewBy, time.Time{}, 0)
		}
	}
	for _, p := range st.Publishers {
		if p.Overdue(now) {
			a := about("overdue", p.Group, p.Channel, p.About, p.LastPublished)
			a.Publisher = p.Publisher
			out = append(out, a)
		}
	}
	for _, c := range st.Channels {
		if c.Readers == 0 && c.Published > 0 && c.Stage.Publishing() {
			out = append(out, about("no_readers", c.Group, c.Channel, c.About, time.Time{}))
		}
	}
	for _, c := range st.Certificates {
		if c.Expires.Sub(now) > expiryNotice {
			continue
		}
		if ok, err := s.Storage.Catalogue.Manages(r.Context(), by.AccountRef, c.Account.Group); err != nil {
			return err
		} else if ok {
			out = append(out, attentionJSON{Kind: "certificate_expiring", Group: c.Account.Group, Account: c.Account.String(), Deadline: stampOrNull(c.Expires)})
		}
	}
	if by.Administrator && group == "" {
		if c := s.Storage.Clock(); c.Jump != 0 {
			out = append(out, attentionJSON{Kind: "clock_jumped", Since: stampOrNull(c.Detected)})
		}
		if st.Damaged > 0 {
			out = append(out, attentionJSON{Kind: "files_damaged", Files: st.Damaged})
		}
	}
	slices.SortStableFunc(out, func(a, b attentionJSON) int {
		text := func(s *string) string {
			if s == nil {
				return ""
			}
			return *s
		}
		return cmp.Or(cmp.Compare(len(text(a.Silenced)), len(text(b.Silenced))),
			cmp.Compare(slices.Index(attentionKinds, a.Kind), slices.Index(attentionKinds, b.Kind)),
			cmp.Compare(text(a.Since), text(b.Since)), cmp.Compare(a.Group+"/"+a.Channel, b.Group+"/"+b.Channel))
	})
	s.json(w, http.StatusOK, struct {
		Time  string          `json:"time"`
		Items []attentionJSON `json:"items"`
	}{stamp(now), out})
	return nil
}
