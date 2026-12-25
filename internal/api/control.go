package api

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// This file is for deciding who may do what, and for seeing what they did.

type grantJSON struct {
	ID        string `json:"id"`
	Account   string `json:"account"`
	Role      string `json:"role"`
	Granted   string `json:"granted"`
	GrantedBy string `json:"granted_by"`
}

func showGrant(g catalogue.Grant) grantJSON {
	return grantJSON{g.ID, g.Account.String(), g.Role, stamp(g.Created.At), g.Created.By}
}

func (s *Server) listRoles(w http.ResponseWriter, r *http.Request, _ caller) error {
	gs, err := s.Storage.Catalogue.ListGrants(r.Context(), r.PathValue("group"))
	if err != nil {
		return err
	}
	out := []grantJSON{}
	for _, g := range gs {
		out = append(out, showGrant(g))
	}
	s.json(w, http.StatusOK, out)
	return nil
}

func parseAccount(text string) (model.AccountRef, error) {
	a, err := model.ParseAccountRef(text)
	if err != nil {
		return a, model.InvalidField("account", "%q is not in the form {group}/{account}", text)
	}
	return a, nil
}

func (s *Server) grantRole(w http.ResponseWriter, r *http.Request, by caller) error {
	type input struct {
		Account string `json:"account"`
		Role    string `json:"role"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return err
	}
	in, err := decode("role", input{}, body, input{})
	if err != nil {
		return err
	}
	a, err := parseAccount(in.Account)
	if err != nil {
		return err
	}
	g := catalogue.Grant{ID: catalogue.NewID(s.Storage.Now()), Account: a, Role: in.Role, Group: r.PathValue("group"), Created: s.now(by)}
	if err := s.Storage.Catalogue.GrantRole(r.Context(), g); err != nil {
		return err
	}
	s.json(w, http.StatusCreated, showGrant(g))
	return nil
}

func (s *Server) revokeRole(w http.ResponseWriter, r *http.Request, by caller) error {
	if err := s.Storage.Catalogue.RevokeRole(r.Context(), r.PathValue("group"), r.PathValue("role"), s.now(by)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) listAdministrators(w http.ResponseWriter, r *http.Request, _ caller) error {
	as, err := s.Storage.Catalogue.Administrators(r.Context())
	if err != nil {
		return err
	}
	s.json(w, http.StatusOK, names(as))
	return nil
}

func (s *Server) addAdministrator(w http.ResponseWriter, r *http.Request, by caller) error {
	type input struct {
		Account string `json:"account"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return err
	}
	in, err := decode("administrator", input{}, body, input{})
	if err != nil {
		return err
	}
	a, err := parseAccount(in.Account)
	if err != nil {
		return err
	}
	if err := s.Storage.Catalogue.MakeAdministrator(r.Context(), a, s.now(by)); errors.Is(err, model.ErrNotFound) {
		return model.AtField("account", err)
	} else if err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) removeAdministrator(w http.ResponseWriter, r *http.Request, by caller) error {
	if err := s.Storage.Catalogue.RemoveAdministrator(r.Context(), accountInPath(r, by), s.now(by)); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

type eventJSON struct {
	ID      string         `json:"id"`
	Time    string         `json:"time"`
	Type    string         `json:"type"`
	Subject string         `json:"subject"`
	Account string         `json:"account"`
	Data    catalogue.Data `json:"data"`
}

func showEvents(es []catalogue.Event) []eventJSON {
	out := []eventJSON{}
	for _, e := range es {
		out = append(out, eventJSON{e.ID, stamp(e.At), e.Type, e.Subject, e.Actor, e.Data})
	}
	return out
}

// followEvents returns what happened after some point. If nothing did, it waits.
func (s *Server) followEvents(w http.ResponseWriter, r *http.Request, _ caller) error {
	page, err := pageOf(r)
	if err != nil {
		return err
	}
	wait, err := waitTime(r)
	if err != nil {
		return err
	}
	q := catalogue.EventQuery{Group: r.PathValue("group"), After: page.After, Limit: page.Limit}
	next := page.After
	if q.After == catalogue.Latest {
		es, err := s.Storage.Catalogue.Events(r.Context(), q)
		if err != nil {
			return err
		}
		if next = "0"; len(es) > 0 {
			next = es[0].ID
		}
		q.After = next
	}
	deadline := time.Now().Add(wait)
	for {
		es, err := s.Storage.Catalogue.Events(r.Context(), q)
		if err != nil {
			return err
		}
		left := time.Until(deadline)
		if len(es) > 0 || left <= 0 {
			if len(es) > 0 {
				next = es[len(es)-1].ID
			}
			if next == "" {
				next = "0" // from the beginning
			}
			s.json(w, http.StatusOK, list{showEvents(es), &next})
			return nil
		}
		// They come from everywhere, so just look again now and then.
		select {
		case <-time.After(min(left, 500*time.Millisecond)):
		case <-s.Stopping:
			deadline = time.Now()
		case <-r.Context().Done():
			return r.Context().Err()
		}
	}
}

func (s *Server) listAudit(w http.ResponseWriter, r *http.Request, _ caller) error {
	page, err := pageOf(r)
	if err != nil {
		return err
	}
	if page.After == catalogue.Latest {
		return &badRequest{"after", fmt.Sprintf("%q is only for events", page.After)}
	}
	es, err := s.Storage.Catalogue.Events(r.Context(), catalogue.EventQuery{Group: r.PathValue("group"), Audited: true, Newest: true, After: page.After, Limit: page.Limit + 1})
	if err != nil {
		return err
	}
	out := list{}
	if len(es) > page.Limit {
		es = es[:page.Limit]
		out.Next = &es[page.Limit-1].ID
	}
	out.Items = showEvents(es)
	s.json(w, http.StatusOK, out)
	return nil
}

func (s *Server) clockState(w http.ResponseWriter, _ *http.Request, _ caller) error {
	c := s.Storage.Clock()
	var accepts *string
	if c.Accepts != 0 {
		accepts = stampOrNull(c.Now.Add(c.Accepts))
	}
	s.json(w, http.StatusOK, map[string]any{
		"time":         stamp(c.Now),
		"trusted_time": stamp(c.Trusted),
		"jump_seconds": int64(c.Jump / time.Second),
		"detected":     stampOrNull(c.Detected),
		"accepted_at":  accepts,
	})
	return nil
}

func (s *Server) acceptClock(w http.ResponseWriter, r *http.Request, by caller) error {
	if err := s.Storage.AcceptClock(r.Context(), by.String()); err != nil {
		return err
	}
	return s.clockState(w, r, by)
}
