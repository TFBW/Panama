package api

import (
	"cmp"
	"fmt"
	"net/http"
	"strings"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/model"
)

// This file is work queues: claim a message, work on it, and delete it.

type workJSON struct {
	Item         string `json:"item"`
	Subscription string `json:"subscription"`
	Claimed      string `json:"claimed"`
	Account      string `json:"account"`
	Worker       string `json:"worker,omitempty"`
	Claims       int    `json:"claims"`
	pendingJSON
}

// describeWork gives an item as text and for JSON. An absent worker is "-" in
// the text, which no name can be, because shells join up empty fields.
func describeWork(i catalogue.Work) (string, workJSON) {
	return strings.Join([]string{i.Item, i.Subscription.String(), i.Message, i.Fingerprint.String(), stamp(i.Claimed), i.Account.String(), cmp.Or(i.Worker, "-"), i.Name}, "\t") + "\n",
		workJSON{i.Item, i.Subscription.String(), stamp(i.Claimed), i.Account.String(), i.Worker, i.Claims, describe(i.Pending)}
}

func (s *Server) replyWork(w http.ResponseWriter, r *http.Request, items []catalogue.Work) {
	var text strings.Builder
	out := []workJSON{}
	for _, i := range items {
		line, j := describeWork(i)
		text.WriteString(line)
		out = append(out, j)
	}
	s.reply(w, r, http.StatusOK, text.String(), out)
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	wait, err := waitTime(r)
	if err != nil {
		return err
	}
	worker := r.URL.Query().Get("worker")
	if worker != "" && model.CheckName(worker) != nil {
		return &badRequest{"worker", fmt.Sprintf("%q is not acceptable as the name of a worker", worker)}
	}
	item, ok, err := s.Storage.Claim(r.Context(), by, sub, worker, wait, s.Stopping)
	if err != nil {
		return err
	}
	s.notice(w, r, sub.ChannelRef)
	if !ok {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	text, j := describeWork(item)
	s.reply(w, r, http.StatusOK, text, j)
	return nil
}

func (s *Server) listWork(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	items, err := s.Storage.Catalogue.Work(r.Context(), by, maxPending)
	if err != nil {
		return err
	}
	s.replyWork(w, r, items)
	return nil
}

func (s *Server) listClaimed(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	items, err := s.Storage.Catalogue.Claimed(r.Context(), by, sub, maxPending)
	if err != nil {
		return err
	}
	s.replyWork(w, r, items)
	return nil
}

func (s *Server) fetchWork(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	item, f, err := s.Storage.FetchWork(r.Context(), by, r.PathValue("item"))
	if err != nil {
		return err
	}
	defer f.Close()
	s.download(w, r, item.Subscription, item.Pending, f)
	return nil
}

func (s *Server) finishWork(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	var fp *model.Fingerprint
	if q := r.URL.Query(); q.Has("fingerprint") {
		f, err := fingerprint(q.Get("fingerprint"), "fingerprint")
		if err != nil {
			return err
		}
		fp = &f
	}
	if err := s.Storage.FinishWork(r.Context(), by, r.PathValue("item"), fp); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (s *Server) requeue(w http.ResponseWriter, r *http.Request, by model.AccountRef) error {
	sub, err := subscription(r)
	if err != nil {
		return err
	}
	if err := s.Storage.Requeue(r.Context(), by, sub, r.PathValue("message")); err != nil {
		return err
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
