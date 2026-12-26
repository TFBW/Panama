package api

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

// This file is the utility functions: small things that scripts would
// otherwise have to work out for themselves.

const maxText = 1000 // the longest text to make a filename from, in bytes

// clock tells anyone the time. A client whose own clock is wrong may be unable
// to identify itself, so this does not ask who it is.
func (s *Server) clock(w http.ResponseWriter, r *http.Request) {
	now := s.Storage.Now().Unix()
	s.reply(w, r, http.StatusOK, fmt.Sprintln(now), struct {
		Time int64 `json:"time"`
	}{now})
}

// source says where a request came from, in the form that an account's record takes.
// Sent through a proxy with a made-up X-Forwarded-For, it shows whether the proxy
// can be relied on.
func (s *Server) source(w http.ResponseWriter, r *http.Request) {
	from := placeOf(r)
	text := func(a netip.Addr) *string {
		if !a.IsValid() {
			return nil
		}
		t := a.String()
		return &t
	}
	s.reply(w, r, http.StatusOK, fmt.Sprintln(from), struct {
		Address *string `json:"address"`
		Proxy   *string `json:"proxy"`
	}{text(from.Client), text(from.Proxy)})
}

// policy is a limit or setting that applies to an account. In text, a list has
// one item to a line, and no limit is an empty line.
type policy struct {
	key   string
	value any
	lines []string
}

func number(n *int64) []string {
	if n == nil {
		return []string{""}
	}
	return []string{strconv.FormatInt(*n, 10)}
}

func (s *Server) policies(by caller) []policy {
	set := s.Storage.Settings
	var maxFile *int64
	if set.MaxFile > 0 {
		maxFile = &set.MaxFile
	}
	days, wait := int64(set.StagingLife/(24*time.Hour)), int64(maxWait/time.Second)
	quota := s.Storage.Quota(by.Account)
	return []policy{
		{"fingerprint_algorithms", []string{"sha256"}, []string{"sha256"}},
		{"max_file_bytes", maxFile, number(maxFile)},
		{"staging_days", days, number(&days)},
		{"staging_quota_bytes", quota, number(quota)},
		{"max_wait_seconds", wait, number(&wait)},
	}
}

func (s *Server) listPolicies(w http.ResponseWriter, r *http.Request, by caller) error {
	var text strings.Builder
	all := map[string]any{}
	for _, p := range s.policies(by) {
		all[p.key] = p.value
		fmt.Fprintf(&text, "%s\t%s\n", p.key, strings.Join(p.lines, " "))
	}
	s.reply(w, r, http.StatusOK, text.String(), all)
	return nil
}

func (s *Server) onePolicy(w http.ResponseWriter, r *http.Request, by caller) error {
	for _, p := range s.policies(by) {
		if p.key == r.PathValue("key") {
			s.reply(w, r, http.StatusOK, strings.Join(p.lines, "\n")+"\n", p.value)
			return nil
		}
	}
	return fmt.Errorf("%w: policy %q", model.ErrNotFound, r.PathValue("key"))
}

// version says which Panama this is. Strangers are not told, because it would
// help them to look up what is wrong with it.
func (s *Server) version(w http.ResponseWriter, r *http.Request, _ caller) error {
	s.reply(w, r, http.StatusOK, s.Version+"\n", struct {
		Version string `json:"version"`
	}{s.Version})
	return nil
}

// address says where to transfer files, for commands that somebody is to run
// elsewhere. Whoever asks can reach this server by the name in the request, so
// that is the best guess unless the settings say.
func (s *Server) address(w http.ResponseWriter, r *http.Request, _ caller) error {
	a := s.Address
	if at, ok := s.Transfer.(*net.TCPAddr); a == "" && ok {
		host := at.IP.String()
		if !at.IP.IsLoopback() { // or no other name would work
			host = (&url.URL{Host: r.Host}).Hostname()
		}
		scheme := "http"
		if s.TransferHTTPS {
			scheme = "https"
		}
		a = scheme + "://" + net.JoinHostPort(host, strconv.Itoa(at.Port))
	}
	s.reply(w, r, http.StatusOK, a+"\n", struct {
		Transfer string `json:"transfer"`
	}{a})
	return nil
}

func (s *Server) filename(w http.ResponseWriter, r *http.Request, _ caller) error {
	text := r.URL.Query().Get("text")
	if text == "" || len(text) > maxText {
		return model.InvalidField("text", "text must have from 1 to %d bytes", maxText)
	}
	name := makeFilename(text)
	s.reply(w, r, http.StatusOK, name+"\n", struct {
		Name string `json:"name"`
	}{name})
	return nil
}

var (
	unacceptable = regexp.MustCompile(`[^A-Za-z0-9._~-]+`)
	extension    = regexp.MustCompile(`\.[A-Za-z0-9]{1,20}$`)
)

// makeFilename turns any text into an acceptable name. Text that is already
// acceptable is not changed.
func makeFilename(text string) string {
	if model.CheckName(text) == nil {
		return text
	}
	text = unacceptable.ReplaceAllString(text, "\x00")
	// Do not leave a gap at the end, or before an extension.
	text = strings.TrimSuffix(strings.ReplaceAll(text, "\x00.", "."), "\x00")
	text = strings.ReplaceAll(text, "\x00", "_")
	if model.CheckName(text[:min(1, len(text))]) != nil {
		text = "_" + text // it was empty, or began with something like "."
	}
	if len(text) > model.MaxNameLength {
		ext := extension.FindString(text)
		text = text[:model.MaxNameLength-len(ext)] + ext
	}
	return text
}

// preview says what a file would be called, for whoever could publish it.
func (s *Server) preview(w http.ResponseWriter, r *http.Request, by caller) error {
	to, err := parseTarget(r.URL.Query().Get("channel"))
	if err != nil {
		return err
	}
	name, err := s.Storage.Preview(r.Context(), by.AccountRef, to, r.URL.Query().Get("name"))
	if err != nil {
		return err
	}
	s.reply(w, r, http.StatusOK, name+"\n", struct {
		Name string `json:"name"`
	}{name})
	return nil
}

// settings shows an administrator what the server was started with.
func (s *Server) settings(w http.ResponseWriter, _ *http.Request, _ caller) error {
	s.json(w, http.StatusOK, s.Configuration)
	return nil
}
