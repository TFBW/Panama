package api

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/metrics"
	"github.com/TFBW/Panama/internal/model"
)

// This file is for noticing silence, and doing something about it: notes, whom
// to ask and what, who is affected, and metrics.

type noteJSON struct {
	ID     string `json:"id"`
	Time   string `json:"time"`
	Author string `json:"author"`
	Text   string `json:"text"`
}

func showNotes(ns []catalogue.Note) []noteJSON {
	out := []noteJSON{}
	for _, n := range ns {
		out = append(out, noteJSON{n.ID, stamp(n.At), n.Author, n.Text})
	}
	return out
}

func subject(r *http.Request) catalogue.Subject {
	return catalogue.Subject{Channel: pathChannel(r), Publisher: r.PathValue("publisher"), Subscription: r.PathValue("subscription")}
}

func pathSubscription(r *http.Request) model.SubscriptionRef {
	return model.SubscriptionRef{ChannelRef: pathChannel(r), Subscription: r.PathValue("subscription")}
}

// list is one page of a list.
type list struct {
	Items any     `json:"items"`
	Next  *string `json:"next"`
}

func (s *Server) listNotes(w http.ResponseWriter, r *http.Request, _ caller) error {
	page, err := pageOf(r)
	if err != nil {
		return err
	}
	ns, err := s.Storage.Catalogue.ListNotes(r.Context(), subject(r), page.After, page.Limit+1)
	if err != nil {
		return err
	}
	out := list{}
	if len(ns) > page.Limit {
		ns = ns[:page.Limit]
		out.Next = &ns[page.Limit-1].ID
	}
	out.Items = showNotes(ns)
	s.json(w, http.StatusOK, out)
	return nil
}

func (s *Server) addNote(w http.ResponseWriter, r *http.Request, by caller) error {
	type input struct {
		Text string `json:"text"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return err
	}
	in, err := decode("note", input{}, body, input{})
	if err != nil {
		return err
	}
	n, err := s.Storage.Catalogue.AddNote(r.Context(), subject(r), catalogue.Note{At: s.Storage.Now(), Author: by.String(), Text: in.Text})
	if err != nil {
		return err
	}
	s.json(w, http.StatusCreated, showNotes([]catalogue.Note{n})[0])
	return nil
}

func (s *Server) mySubscriptions(w http.ResponseWriter, r *http.Request, by caller) error {
	page, err := pageOf(r)
	if err != nil {
		return err
	}
	page.Limit++
	subs, err := s.Storage.Catalogue.ListAccountSubscriptions(r.Context(), by.AccountRef, page)
	if err != nil {
		return err
	}
	out := list{}
	if len(subs) == page.Limit {
		subs = subs[:page.Limit-1]
		next := subs[len(subs)-1].String()
		out.Next = &next
	}
	items := []any{}
	for _, x := range subs {
		items = append(items, s.showSubscription(x))
	}
	out.Items = items
	s.json(w, http.StatusOK, out)
	return nil
}

// everything calls fetch for one page after another, and shows what it gets. It
// leaves out whatever show returns nil for.
func everything[T any](ctx context.Context, fetch func(context.Context, catalogue.Page) ([]T, error), name func(T) string, show func(T) any) ([]any, error) {
	out := []any{}
	p := catalogue.Page{Limit: maxLimit}
	for {
		xs, err := fetch(ctx, p)
		if err != nil {
			return nil, err
		}
		for _, x := range xs {
			if v := show(x); v != nil {
				out = append(out, v)
			}
		}
		if len(xs) < p.Limit {
			return out, nil
		}
		p.After = name(xs[len(xs)-1])
	}
}

// impact shows who would be affected if a channel were turned off.
func (s *Server) impact(w http.ResponseWriter, r *http.Request, _ caller) error {
	c, ref := s.Storage.Catalogue, pathChannel(r)
	ch, err := c.GetChannel(r.Context(), ref)
	if err != nil {
		return err
	}
	publishers, err := everything(r.Context(), func(ctx context.Context, p catalogue.Page) ([]catalogue.Publisher, error) {
		return c.ListPublishers(ctx, ref, p)
	}, func(p catalogue.Publisher) string { return p.Publisher }, func(p catalogue.Publisher) any {
		if !p.Ended.IsZero() {
			return nil
		}
		return s.showPublisher(p)
	})
	if err != nil {
		return err
	}
	subscriptions, err := everything(r.Context(), func(ctx context.Context, p catalogue.Page) ([]catalogue.Subscription, error) {
		return c.ListSubscriptions(ctx, ref, p)
	}, func(x catalogue.Subscription) string { return x.Subscription }, func(x catalogue.Subscription) any {
		if !x.Ended.IsZero() {
			return nil
		}
		return s.showSubscription(x)
	})
	if err != nil {
		return err
	}
	s.json(w, http.StatusOK, map[string]any{"channel": s.channels().show(ch), "publishers": publishers, "subscriptions": subscriptions})
	return nil
}

func (s *Server) followUp(w http.ResponseWriter, r *http.Request, _ caller) error {
	f, err := s.Storage.FollowUp(r.Context(), pathSubscription(r))
	if err != nil {
		return err
	}
	var hours *float64
	if f.UsualInterval != 0 {
		h := f.UsualInterval.Round(time.Minute).Hours()
		hours = &h
	}
	s.json(w, http.StatusOK, map[string]any{
		"channel_purpose":      f.Channel.Purpose,
		"subscription":         s.showSubscription(f.Subscription),
		"usual_interval_hours": hours,
		"first_loss":           stampOrNull(f.Subscription.FirstLoss()),
		"notes":                showNotes(f.Notes),
		"draft":                f.Draft,
	})
	return nil
}

func (s *Server) replySubscription(w http.ResponseWriter, r *http.Request) error {
	x, err := s.Storage.Catalogue.GetSubscription(r.Context(), pathSubscription(r))
	if err != nil {
		return err
	}
	s.json(w, http.StatusOK, s.showSubscription(x))
	return nil
}

func (s *Server) silence(w http.ResponseWriter, r *http.Request, by caller) error {
	type input struct {
		Until *string `json:"until"`
		Note  string  `json:"note"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return err
	}
	if _, ok := body["until"]; !ok {
		return model.InvalidField("until", "until is required; null ends the silence now")
	}
	in, err := decode("silence", input{}, body, input{})
	if err != nil {
		return err
	}
	now := s.Storage.Now()
	var until time.Time
	what := "Alerts are on again: "
	if in.Until != nil {
		if until, err = time.Parse(time.RFC3339, *in.Until); err != nil {
			return model.InvalidField("until", "%q is not a time such as 2027-01-31T09:00:00Z", *in.Until)
		}
		if !until.After(now) {
			return model.InvalidField("until", "that time has passed")
		}
		what = "Alerts are silenced until " + stamp(until) + ": "
	}
	note := catalogue.Note{At: now, Author: by.String(), Text: in.Note}
	if err := note.Check(); err != nil {
		return model.InvalidField("note", "say why, in at most %d bytes", catalogue.MaxNote)
	}
	if note.Text = what + note.Text; len(note.Text) > catalogue.MaxNote {
		return model.InvalidField("note", "the note is too long")
	}
	if err := s.Storage.Catalogue.Silence(r.Context(), pathSubscription(r), until, note); err != nil {
		return err
	}
	return s.replySubscription(w, r)
}

func (s *Server) reconfirm(w http.ResponseWriter, r *http.Request, by caller) error {
	type input struct {
		Note string `json:"note"`
	}
	in := input{}
	if r.ContentLength != 0 {
		body, err := readObject(w, r, "application/json")
		if err != nil {
			return err
		}
		if in, err = decode("confirmation", input{}, body, input{}); err != nil {
			return err
		}
	}
	next := s.Storage.NextReview()
	text := "Confirmed that this is still needed."
	if !next.IsZero() {
		text = fmt.Sprintf("Confirmed that this is still needed. The next review is on %s.", next.Format(time.DateOnly))
	}
	if in.Note != "" {
		text += " " + in.Note
	}
	if len(text) > catalogue.MaxNote {
		return model.InvalidField("note", "the note is too long")
	}
	note := catalogue.Note{At: s.Storage.Now(), Author: by.String(), Text: text}
	if err := s.Storage.Catalogue.Reconfirm(r.Context(), by.AccountRef, pathSubscription(r), next, note); err != nil {
		return err
	}
	return s.replySubscription(w, r)
}

func (s *Server) groupMetrics(w http.ResponseWriter, r *http.Request, _ caller) error {
	fs, err := metrics.Group(r.Context(), s.Storage.Catalogue, s.events(), r.PathValue("group"), s.Storage.Now())
	if err != nil {
		return err
	}
	writeMetrics(w, fs)
	return nil
}

func writeMetrics(w http.ResponseWriter, fs []metrics.Family) {
	w.Header().Set("Content-Type", metrics.ContentType)
	w.Header().Set("Cache-Control", "no-store")
	_ = metrics.Write(w, fs) // if it fails, the client has gone
}

// MetricsHandler serves the metrics of the whole server, to anyone who asks.
// about supplies those that the catalogue does not know.
func (s *Server) MetricsHandler(about func(context.Context) (metrics.Server, error)) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
		server, err := about(r.Context())
		if err == nil {
			var fs []metrics.Family
			if fs, err = metrics.All(r.Context(), s.Storage.Catalogue, s.events(), server, s.Storage.Now()); err == nil {
				writeMetrics(w, fs)
				return
			}
		}
		if r.Context().Err() == nil {
			s.Log.Error("metrics failed", "error", err)
		}
		http.Error(w, "the metrics are not available; the server's log says why", http.StatusInternalServerError)
	})
	return mux
}

var ignored = metrics.NewEvents()

func (s *Server) events() *metrics.Events {
	if s.Events == nil {
		return ignored
	}
	return s.Events
}
