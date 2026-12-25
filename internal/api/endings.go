package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// This file is for bringing things to an end, and for looking back at them.

type deliveryJSON struct {
	Subscription string          `json:"subscription"`
	State        catalogue.State `json:"state"`
	First        *string         `json:"first_fetched"`
	Last         *string         `json:"last_fetched"`
	Settled      *string         `json:"settled"`
}

type messageJSON struct {
	Message     string         `json:"message"`
	Fingerprint *string        `json:"fingerprint"`
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Publisher   string         `json:"publisher"`
	Published   string         `json:"published"`
	Available   bool           `json:"content_available"`
	Missing     bool           `json:"content_missing"`
	Declared    bool           `json:"declared_only"`
	Withdrawn   *string        `json:"withdrawn"`
	WithdrawnBy *string        `json:"withdrawn_by"`
	Reason      *string        `json:"withdrawal_reason"`
	Deliveries  []deliveryJSON `json:"deliveries"`
}

// showMessages describes messages to somebody. Quoting a fingerprint can be
// enough to publish a file that one never had, so only those who have a part in
// the channel, and administrators, see them.
func (s *Server) showMessages(r *http.Request, by caller, ch model.ChannelRef, ms []catalogue.Message) ([]messageJSON, error) {
	trusted := by.Administrator
	if !trusted {
		var err error
		if trusted, err = s.Storage.Catalogue.Involved(r.Context(), by.AccountRef, ch); err != nil {
			return nil, err
		}
	}
	out := []messageJSON{}
	for _, m := range ms {
		j := messageJSON{Message: m.ID, Name: m.Name, Description: m.Description, Publisher: m.Publisher, Published: stamp(m.Published),
			Available: m.Kept && !m.Damaged, Missing: m.Damaged, Declared: !m.Uploaded, Withdrawn: stampOrNull(m.Withdrawal.At), Deliveries: []deliveryJSON{}}
		if trusted {
			fp := m.Fingerprint.String()
			j.Fingerprint = &fp
		}
		if j.Withdrawn != nil {
			j.WithdrawnBy, j.Reason = &m.Withdrawal.By, &m.Withdrawal.Reason
		}
		for _, d := range m.Deliveries {
			j.Deliveries = append(j.Deliveries, deliveryJSON{d.Subscription, d.State, stampOrNull(d.First), stampOrNull(d.Last), stampOrNull(d.Settled)})
		}
		out = append(out, j)
	}
	return out, nil
}

func (s *Server) listMessages(w http.ResponseWriter, r *http.Request, by caller) error {
	page, err := pageOf(r)
	if err != nil {
		return err
	}
	ch := pathChannel(r)
	ms, err := s.Storage.Catalogue.ListMessages(r.Context(), ch, page.After, page.Limit+1)
	if err != nil {
		return err
	}
	out := list{}
	if len(ms) > page.Limit {
		ms = ms[:page.Limit]
		out.Next = &ms[page.Limit-1].ID
	}
	if out.Items, err = s.showMessages(r, by, ch, ms); err != nil {
		return err
	}
	s.json(w, http.StatusOK, out)
	return nil
}

func (s *Server) getMessage(w http.ResponseWriter, r *http.Request, by caller) error {
	ch := pathChannel(r)
	m, err := s.Storage.Catalogue.GetMessage(r.Context(), ch, r.PathValue("message"))
	if err != nil {
		return err
	}
	out, err := s.showMessages(r, by, ch, []catalogue.Message{m})
	if err != nil {
		return err
	}
	s.json(w, http.StatusOK, out[0])
	return nil
}

// reason reads why something is to end.
func (s *Server) reason(w http.ResponseWriter, r *http.Request, by caller) (catalogue.Note, error) {
	type input struct {
		Reason string `json:"reason"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return catalogue.Note{}, err
	}
	in, err := decode("reason", input{}, body, input{})
	return catalogue.Note{At: s.Storage.Now(), Author: by.String(), Text: in.Reason}, err
}

func (s *Server) withdraw(w http.ResponseWriter, r *http.Request, by caller) error {
	why, err := s.reason(w, r, by)
	if err != nil {
		return err
	}
	if err := s.Storage.Withdraw(r.Context(), by.AccountRef, pathChannel(r), r.PathValue("message"), why); err != nil {
		return err
	}
	return s.getMessage(w, r, by)
}

func (s *Server) endPublisher(w http.ResponseWriter, r *http.Request, by caller) error {
	why, err := s.reason(w, r, by)
	if err != nil {
		return err
	}
	ref := model.PublisherRef{ChannelRef: pathChannel(r), Publisher: r.PathValue("publisher")}
	if err := s.Storage.Catalogue.EndPublisher(r.Context(), ref, why); err != nil {
		return err
	}
	p, err := s.Storage.Catalogue.GetPublisher(r.Context(), ref)
	if err != nil {
		return err
	}
	s.json(w, http.StatusOK, s.showPublisher(p))
	return nil
}

func (s *Server) endSubscription(w http.ResponseWriter, r *http.Request, by caller) error {
	why, err := s.reason(w, r, by)
	if err != nil {
		return err
	}
	if err := s.Storage.Catalogue.EndSubscription(r.Context(), by.AccountRef, pathSubscription(r), why); err != nil {
		return err
	}
	return s.replySubscription(w, r)
}

// notice adds a header for each of some channels that is on its way out, so that
// those who use it hear of it. Call it before replying. If it fails, it says
// nothing: the client must hear what became of its request.
func (s *Server) notice(w http.ResponseWriter, r *http.Request, chs ...model.ChannelRef) {
	for _, ref := range chs {
		ch, err := s.Storage.Catalogue.GetChannel(r.Context(), ref)
		if err != nil || ch.Stage == catalogue.Active {
			continue
		}
		text := strings.TrimSpace(fmt.Sprintf("%s is %s. %s", ref, ch.Stage, ch.Notice))
		w.Header().Add("Panama-Notice", strings.Map(func(c rune) rune {
			if c < ' ' || c > '~' { // which headers cannot be relied on to carry
				return '?'
			}
			return c
		}, text))
	}
}
