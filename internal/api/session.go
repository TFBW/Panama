package api

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

// This file is for people with browsers. A program proves who it is with every
// request; a browser does so once, and then has a cookie.

// Over HTTPS the name has a prefix that makes browsers refuse the cookie from
// anything but this very host, over HTTPS.
const (
	plainCookie  = "panama_session"
	secureCookie = "__Host-panama_session"
)

func cookieName(r *http.Request) string {
	if r.TLS != nil {
		return secureCookie
	}
	return plainCookie
}

func sessionID(r *http.Request) string {
	if c, err := r.Cookie(cookieName(r)); err == nil {
		return c.Value
	}
	return ""
}

func setSession(w http.ResponseWriter, r *http.Request, id string) {
	c := &http.Cookie{Name: cookieName(r), Value: id, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteStrictMode}
	if id == "" {
		c.MaxAge = -1
	}
	http.SetCookie(w, c)
}

type errTooMany struct{ wait time.Duration }

func (e *errTooMany) Error() string {
	return fmt.Sprintf("too many wrong passwords; try again in %s", e.wait.Round(time.Second))
}

func (s *Server) checkSession(r *http.Request) (by caller, err error) {
	if err := s.private(r); err != nil {
		return by, err
	}
	by.method = "session"
	by.Account, by.mustChange, err = s.Storage.Session(r.Context(), sessionID(r))
	if errors.Is(err, model.ErrNoSession) {
		return by, &errIdentity{"session_ended", err.Error()}
	}
	return by, err
}

// fromUI reports whether a request that has a session comes from the pages of
// this server. SameSite is not enough, because the site is the same for every
// port of a host. Not every browser says where a request to read something comes
// from, but all of them do for one to change something.
func fromUI(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		return site == "" || site == "same-origin" || site == "none"
	}
	return site != "" || r.Header.Get("Origin") != "" // and that is checked for all requests
}

// checkPassword does so, unless there were too many wrong ones.
func (s *Server) checkPassword(r *http.Request, account string, check func(model.AccountRef) error) error {
	from, now := place(r.RemoteAddr), s.Storage.Now()
	if wait := s.tries.begin(now, account, from); wait > 0 {
		return &errTooMany{wait}
	}
	bad := &errIdentity{"identity_invalid", "unknown account or wrong password"}
	ref, err := model.ParseAccountRef(account)
	if err != nil {
		return bad
	}
	err = check(ref)
	switch {
	case errors.Is(err, model.ErrBadSecret):
		return bad
	case errors.Is(err, model.ErrExpiredPassword):
		return &errIdentity{"password_expired", err.Error()}
	case err == nil:
		s.tries.succeed(account, from)
	}
	return err
}

func (s *Server) signIn(w http.ResponseWriter, r *http.Request) error {
	if err := s.private(r); err != nil {
		return err
	}
	type input struct {
		Account  string `json:"account"`
		Password string `json:"password"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return err
	}
	in, err := decode("session", input{}, body, input{})
	if err != nil {
		return err
	}
	var id string
	err = s.checkPassword(r, in.Account, func(a model.AccountRef) (err error) {
		id, err = s.Storage.SignIn(r.Context(), a, in.Password, place(r.RemoteAddr))
		return err
	})
	if err != nil {
		return err
	}
	if old := sessionID(r); old != "" {
		if err := s.Storage.SignOut(r.Context(), old); err != nil {
			return err
		}
	}
	by := caller{method: "session"}
	if by.Account, by.mustChange, err = s.Storage.Session(r.Context(), id); err != nil {
		return err
	}
	if l, ok := w.(*loggedWriter); ok {
		l.account, l.method = by.String(), by.method
	}
	setSession(w, r, id)
	return s.showCaller(w, r, by, http.StatusCreated)
}

func (s *Server) signOut(w http.ResponseWriter, r *http.Request, by caller) error {
	if by.method != "session" {
		return &badRequest{"", "you are not signed in with a browser, so there is no session to end"}
	}
	if err := s.Storage.SignOut(r.Context(), sessionID(r)); err != nil {
		return err
	}
	setSession(w, r, "")
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) changePassword(w http.ResponseWriter, r *http.Request, by caller) error {
	type input struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	body, err := readObject(w, r, "application/json")
	if err != nil {
		return err
	}
	in, err := decode("password", input{}, body, input{})
	if err != nil {
		return err
	}
	// A session may be on a browser that somebody walked away from. A secret or
	// a certificate has just proved who this is.
	id := ""
	if by.method == "session" {
		id = sessionID(r)
		err := s.checkPassword(r, by.String(), func(a model.AccountRef) error {
			_, err := s.Storage.CheckPassword(r.Context(), a, in.Current)
			return err
		})
		var wrong *errIdentity
		if errors.As(err, &wrong) {
			return model.InvalidField("current", "that is not your password") // you are still signed in
		} else if err != nil {
			return err
		}
		if in.New == in.Current {
			return model.InvalidField("new", "choose a password that is different from the last")
		}
	}
	if err := s.Storage.ChangePassword(r.Context(), by.AccountRef, in.New, id); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) resetPassword(w http.ResponseWriter, r *http.Request, by caller) error {
	password, expires, err := s.Storage.ResetPassword(r.Context(), model.AccountRef{Group: r.PathValue("group"), Account: r.PathValue("account")}, by.String())
	if err != nil {
		return err
	}
	s.json(w, http.StatusCreated, struct {
		Password string `json:"password"`
		Expires  string `json:"expires"`
	}{password, stamp(expires)})
	return nil
}

func retryAfter(d time.Duration) string { return strconv.Itoa(int(math.Ceil(d.Seconds()))) }
