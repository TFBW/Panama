package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// This file is for moving channels between servers.

// maxDump is the largest dump of a channel to accept, in bytes. All of it is held
// in memory. A million messages take about 500 MB.
const maxDump = 1 << 30

func flagOf(r *http.Request, name string) (bool, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return false, nil
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return false, &badRequest{name, name + " must be true or false"}
	}
	return b, nil
}

func (s *Server) dumpChannel(w http.ResponseWriter, r *http.Request, by caller) error {
	credentials, err := flagOf(r, "credentials")
	if err != nil {
		return err
	}
	which := core.OwedMessages
	switch v := core.Which(r.URL.Query().Get("messages")); v {
	case "":
	case core.AllMessages, core.OwedMessages, core.NoMessages:
		which = v
	default:
		return &badRequest{"messages", "messages must be all, owed or none"}
	}
	ref := pathChannel(r)
	d, err := s.Storage.DumpChannel(r.Context(), ref, which, credentials, by.String())
	if err != nil {
		return err
	}
	if err := s.Storage.Catalogue.Record(r.Context(), catalogue.DumpEvent(ref, credentials, s.now(by))); err != nil {
		return err
	}
	s.json(w, http.StatusOK, d)
	return nil
}

func (s *Server) restoreChannel(w http.ResponseWriter, r *http.Request, by caller) error {
	if got, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); got != "application/json" {
		return &badRequest{"Content-Type", "the body must be a dump, sent with the header Content-Type: application/json"}
	}
	dry, err := flagOf(r, "dry_run")
	if err != nil {
		return err
	}
	var d catalogue.ChannelDump
	j := json.NewDecoder(http.MaxBytesReader(w, io.NopCloser(&body{r, http.NewResponseController(w), s.IdleTimeout}), maxDump))
	j.DisallowUnknownFields() // rather than lose something without a word
	if err := j.Decode(&d); err != nil {
		return &badRequest{"", fmt.Sprintf("the body is not a dump of a channel: %v", err)}
	} else if _, err := j.Token(); !errors.Is(err, io.EOF) {
		return &badRequest{"", "there is something after the dump"}
	}
	name := d.Channel
	if as := r.URL.Query().Get("as"); as != "" {
		name = as
	}
	target, err := model.ParseChannelRef(name)
	if err != nil {
		return &badRequest{"as", fmt.Sprintf("%q is not in the form {group}/{channel}", name)}
	}
	got, err := s.Storage.Catalogue.RestoreChannel(r.Context(), d, target, s.now(by), dry)
	if err != nil {
		return err
	}
	size := int64(0)
	for _, k := range got.Missing {
		if fp, err := k.Fingerprint(); err == nil {
			size += fp.Length
		}
	}
	status := http.StatusCreated
	if dry {
		status = http.StatusOK
	}
	s.json(w, status, struct {
		Channel  string   `json:"channel"`
		Groups   []string `json:"groups_created"`
		Accounts []string `json:"accounts_created"`
		Existing []string `json:"accounts_existing"`
		Messages int      `json:"messages"`
		Owed     int      `json:"messages_owed"`
		Missing  int      `json:"files_missing"`
		Bytes    int64    `json:"bytes_missing"`
	}{got.Channel.String(), append([]string{}, got.Groups...), names(got.Accounts), names(got.Existing), got.Messages, got.Owed, len(got.Missing), size})
	return nil
}

func (s *Server) readContent(w http.ResponseWriter, r *http.Request, by caller) error {
	p, f, err := s.Storage.Read(r.Context(), by.AccountRef, pathChannel(r), r.PathValue("message"))
	if err != nil {
		return err
	}
	defer f.Close()
	sendFile(w, r, p, f)
	return nil
}

func (s *Server) supplyContent(w http.ResponseWriter, r *http.Request, by caller) error {
	// As in upload, decide what can be decided before any content is sent.
	ch, id := pathChannel(r), r.PathValue("message")
	m, err := s.Storage.CanSupply(r.Context(), ch, id)
	if err != nil {
		return err
	}
	if r.ContentLength < 0 {
		return errLengthRequired
	} else if r.ContentLength != m.Fingerprint.Length {
		return &badRequest{"Content-Length", fmt.Sprintf("the file has %d bytes, and not %d", m.Fingerprint.Length, r.ContentLength)}
	}
	if err := s.Storage.Supply(r.Context(), by.AccountRef, ch, id, &body{r, http.NewResponseController(w), s.IdleTimeout}); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
