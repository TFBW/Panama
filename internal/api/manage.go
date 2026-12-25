package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/model"
)

// This file is the management API. Records of every kind are listed, created,
// read and changed in the same way, so a kind describes only how they differ.

const (
	maxRecord    = 1 << 20 // the largest record accepted, in bytes
	defaultLimit = 100
	maxLimit     = 1000
)

var (
	errNoVersion   = errors.New("send the ETag of the record you are changing, in an If-Match header, so that nobody else's change is overwritten")
	errCrossOrigin = errors.New("requests from other web sites are not accepted")
)

// kind is a kind of record. R is the record, and I is the part of it that
// clients can set.
type kind[R, I any] struct {
	what   string
	secret bool // whether only administrators may see these
	list   func(context.Context, *http.Request, catalogue.Page) ([]R, error)
	get    func(ctx context.Context, r *http.Request, name string) (R, error)
	create func(context.Context, R) error
	update func(context.Context, R) error

	name  func(R) string
	input func(R) I
	show  func(R) any

	// set applies a client's input to a record: an empty one, or that being
	// changed. The request says which group or channel it belongs to.
	set func(r *http.Request, record *R, in I) error

	created func(*R) *catalogue.Created
	version func(*R) *int64
}

type accountHandler func(w http.ResponseWriter, r *http.Request, by caller) error

// administrator limits a handler to administrators.
func administrator(h accountHandler) accountHandler {
	return func(w http.ResponseWriter, r *http.Request, by caller) error {
		if !by.Administrator {
			return fmt.Errorf("%w: only an administrator can do this", model.ErrForbidden)
		}
		return h(w, r, by)
	}
}

type registrar func(pattern string, h accountHandler)

// register adds the handlers for a kind of record. Its list and its items may
// belong to different multiplexers.
func register[R, I any](s *Server, k kind[R, I], lists registrar, list string, items registrar, item string) {
	reader := func(h accountHandler) accountHandler {
		if k.secret {
			return administrator(h)
		}
		return h
	}
	last := item[strings.LastIndex(item, "{")+1 : strings.LastIndex(item, "}")]

	reply := func(w http.ResponseWriter, status int, record R) {
		w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(*k.version(&record), 10)))
		s.json(w, status, k.show(record))
	}

	lists("GET "+list, reader(func(w http.ResponseWriter, r *http.Request, _ caller) error {
		page := catalogue.Page{After: r.URL.Query().Get("after"), Limit: defaultLimit}
		if l := r.URL.Query().Get("limit"); l != "" {
			n, err := strconv.Atoi(l)
			if err != nil || n < 1 || n > maxLimit {
				return &badRequest{"limit", fmt.Sprintf("limit must be from 1 to %d", maxLimit)}
			}
			page.Limit = n
		}
		page.Limit++ // to see whether there are more
		records, err := k.list(r.Context(), r, page)
		if err != nil {
			return err
		}
		out := struct {
			Items []any   `json:"items"`
			Next  *string `json:"next"`
		}{Items: []any{}}
		if len(records) == page.Limit {
			records = records[:page.Limit-1]
			next := k.name(records[len(records)-1])
			out.Next = &next
		}
		for _, record := range records {
			out.Items = append(out.Items, k.show(record))
		}
		s.json(w, http.StatusOK, out)
		return nil
	}))

	lists("POST "+list, administrator(func(w http.ResponseWriter, r *http.Request, by caller) error {
		fields, err := readObject(w, r, "application/json")
		if err != nil {
			return err
		}
		in, err := decode[I](k.what, fields)
		if err != nil {
			return err
		}
		var record R
		if err := k.set(r, &record, in); err != nil {
			return err
		}
		*k.created(&record) = catalogue.Created{At: s.Storage.Now(), By: by.String()}
		if err := k.create(r.Context(), record); err != nil {
			return err
		}
		record, err = k.get(r.Context(), r, k.name(record))
		if err != nil {
			return err
		}
		reply(w, http.StatusCreated, record)
		return nil
	}))

	items("GET "+item, reader(func(w http.ResponseWriter, r *http.Request, _ caller) error {
		record, err := k.get(r.Context(), r, r.PathValue(last))
		if err != nil {
			return err
		}
		reply(w, http.StatusOK, record)
		return nil
	}))

	items("PATCH "+item, administrator(func(w http.ResponseWriter, r *http.Request, _ caller) error {
		match := r.Header.Get("If-Match")
		if match == "" {
			return errNoVersion
		}
		patch, err := readObject(w, r, "application/merge-patch+json")
		if err != nil {
			return err
		}
		record, err := k.get(r.Context(), r, r.PathValue(last))
		if err != nil {
			return err
		}
		if match != strconv.Quote(strconv.FormatInt(*k.version(&record), 10)) {
			return model.ErrStale
		}
		fields, err := object(k.input(record))
		if err != nil {
			return err
		}
		maps.Copy(fields, patch)
		in, err := decode[I](k.what, fields)
		if err != nil {
			return err
		}
		name := k.name(record)
		if err := k.set(r, &record, in); err != nil {
			return err
		}
		if k.name(record) != name {
			return model.InvalidField("name", "the name of a %s cannot be changed; change its title instead", k.what)
		}
		if err := k.update(r.Context(), record); err != nil {
			return err
		}
		if record, err = k.get(r.Context(), r, name); err != nil {
			return err
		}
		reply(w, http.StatusOK, record)
		return nil
	}))
}

// json sends a reply that is always JSON.
func (s *Server) json(w http.ResponseWriter, status int, v any) {
	s.send(w, status, "", v)
}

// readObject reads the JSON object in the body of a request.
func readObject(w http.ResponseWriter, r *http.Request, want string) (map[string]json.RawMessage, error) {
	// Insisting on the type stops a web page from sending one of these with an
	// ordinary form.
	if got, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); got != want {
		return nil, &badRequest{"Content-Type", fmt.Sprintf("the body must be JSON, sent with the header Content-Type: %s", want)}
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecord))
	if err != nil {
		return nil, &badRequest{"", fmt.Sprintf("the body could not be read: %v", err)}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil || fields == nil {
		return nil, &badRequest{"", "the body is not a JSON object"}
	}
	return fields, nil
}

func object(v any) (fields map[string]json.RawMessage, err error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return fields, json.Unmarshal(b, &fields)
}

// decode turns fields into an I, whose own fields must all be in its JSON. A
// null is the same as leaving the field out.
func decode[I any](what string, fields map[string]json.RawMessage) (in I, err error) {
	known, err := object(in)
	if err != nil {
		return in, err
	}
	for _, f := range slices.Sorted(maps.Keys(fields)) {
		if _, ok := known[f]; !ok {
			return in, model.InvalidField(f, "%q is not something that can be set on a %s, at least in this version", f, what)
		}
	}
	b, err := json.Marshal(fields)
	if err != nil {
		return in, err
	}
	var wrong *json.UnmarshalTypeError
	if err := json.Unmarshal(b, &in); errors.As(err, &wrong) {
		return in, model.InvalidField(wrong.Field, "%s cannot be a %s", wrong.Field, wrong.Value)
	} else if err != nil {
		return in, err
	}
	return in, nil
}

// What clients can set on each kind of record. All fields must always appear,
// so none may be marked omitempty.

type aboutInput struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Purpose string `json:"purpose"`
	Team    string `json:"team"`
	Contact string `json:"contact"`
}

func aboutOf(name string, a catalogue.About) aboutInput {
	return aboutInput{name, a.Title, a.Purpose, a.Team, a.Contact}
}

func (a aboutInput) about() catalogue.About {
	return catalogue.About{Title: a.Title, Purpose: a.Purpose, Team: a.Team, Contact: a.Contact}
}

type groupInput struct {
	Name    string `json:"name"`
	Title   string `json:"title"`
	Team    string `json:"team"`
	Contact string `json:"contact"`
}

type accountInput struct {
	Name         string         `json:"name"`
	Title        string         `json:"title"`
	Kind         catalogue.Kind `json:"kind"`
	Team         string         `json:"team"`
	Contact      string         `json:"contact"`
	StagingQuota *int64         `json:"staging_quota_bytes"`
	Disabled     bool           `json:"disabled"`
}

type channelInput struct {
	aboutInput
	Content string `json:"content"`
}

type publisherInput struct {
	aboutInput
	Accounts []string `json:"accounts"`
}

type subscriptionInput struct {
	aboutInput
	Depends  string   `json:"depends"`
	Queue    bool     `json:"queue"`
	Accounts []string `json:"accounts"`
}

// createdJSON is what every record says about its origin.
type createdJSON struct {
	Created   string `json:"created"`
	CreatedBy string `json:"created_by"`
}

func origin(c catalogue.Created) createdJSON { return createdJSON{stamp(c.At), c.By} }

func stampOrNull(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := stamp(t)
	return &s
}

func names(refs []model.AccountRef) []string {
	out := []string{}
	for _, r := range refs {
		out = append(out, r.String())
	}
	return out
}

func accounts(names []string) ([]model.AccountRef, error) {
	var out []model.AccountRef
	for _, n := range names {
		r, err := model.ParseAccountRef(n)
		if err != nil {
			return nil, model.InvalidField("accounts", "%q is not in the form {group}/{account}", n)
		}
		out = append(out, r)
	}
	return out, nil
}

func pathChannel(r *http.Request) model.ChannelRef {
	return model.ChannelRef{Group: r.PathValue("group"), Channel: r.PathValue("channel")}
}

func (s *Server) groups() kind[catalogue.Group, groupInput] {
	c := s.Storage.Catalogue
	return kind[catalogue.Group, groupInput]{
		what: "group",
		list: func(ctx context.Context, _ *http.Request, p catalogue.Page) ([]catalogue.Group, error) {
			return c.ListGroups(ctx, p)
		},
		get: func(ctx context.Context, _ *http.Request, name string) (catalogue.Group, error) {
			return c.GetGroup(ctx, name)
		},
		create: c.CreateGroup,
		update: c.UpdateGroup,
		name:   func(g catalogue.Group) string { return g.Name },
		input:  func(g catalogue.Group) groupInput { return groupInput{g.Name, g.Title, g.Team, g.Contact} },
		show: func(g catalogue.Group) any {
			return struct {
				groupInput
				createdJSON
			}{groupInput{g.Name, g.Title, g.Team, g.Contact}, origin(g.Created)}
		},
		set: func(_ *http.Request, g *catalogue.Group, in groupInput) error {
			g.Name, g.Title, g.Team, g.Contact = in.Name, in.Title, in.Team, in.Contact
			return nil
		},
		created: func(g *catalogue.Group) *catalogue.Created { return &g.Created },
		version: func(g *catalogue.Group) *int64 { return &g.Version },
	}
}

func (s *Server) accounts() kind[catalogue.Account, accountInput] {
	c := s.Storage.Catalogue
	input := func(a catalogue.Account) accountInput {
		return accountInput{a.Account, a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, a.Disabled}
	}
	return kind[catalogue.Account, accountInput]{
		what:   "account",
		secret: true,
		list: func(ctx context.Context, r *http.Request, p catalogue.Page) ([]catalogue.Account, error) {
			return c.ListAccounts(ctx, r.PathValue("group"), p)
		},
		get: func(ctx context.Context, r *http.Request, name string) (catalogue.Account, error) {
			return c.GetAccount(ctx, model.AccountRef{Group: r.PathValue("group"), Account: name})
		},
		create: c.CreateAccount,
		update: c.UpdateAccount,
		name:   func(a catalogue.Account) string { return a.Account },
		input:  input,
		show: func(a catalogue.Account) any {
			return struct {
				accountInput
				Group         string `json:"group"`
				Administrator bool   `json:"administrator"`
				createdJSON
			}{input(a), a.Group, a.Administrator, origin(a.Created)}
		},
		set: func(r *http.Request, a *catalogue.Account, in accountInput) error {
			a.AccountRef = model.AccountRef{Group: r.PathValue("group"), Account: in.Name}
			a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, a.Disabled = in.Title, in.Kind, in.Team, in.Contact, in.StagingQuota, in.Disabled
			return nil
		},
		created: func(a *catalogue.Account) *catalogue.Created { return &a.Created },
		version: func(a *catalogue.Account) *int64 { return &a.Version },
	}
}

func (s *Server) channels() kind[catalogue.Channel, channelInput] {
	c := s.Storage.Catalogue
	input := func(ch catalogue.Channel) channelInput {
		return channelInput{aboutOf(ch.Channel, ch.About), ch.Content}
	}
	return kind[catalogue.Channel, channelInput]{
		what: "channel",
		list: func(ctx context.Context, r *http.Request, p catalogue.Page) ([]catalogue.Channel, error) {
			return c.ListChannels(ctx, r.PathValue("group"), p)
		},
		get: func(ctx context.Context, r *http.Request, name string) (catalogue.Channel, error) {
			return c.GetChannel(ctx, model.ChannelRef{Group: r.PathValue("group"), Channel: name})
		},
		create: c.CreateChannel,
		update: c.UpdateChannel,
		name:   func(ch catalogue.Channel) string { return ch.Channel },
		input:  input,
		show: func(ch catalogue.Channel) any {
			return struct {
				channelInput
				Group   string `json:"group"`
				Readers int    `json:"readers"`
				createdJSON
			}{input(ch), ch.Group, ch.Readers, origin(ch.Created)}
		},
		set: func(r *http.Request, ch *catalogue.Channel, in channelInput) error {
			ch.ChannelRef = model.ChannelRef{Group: r.PathValue("group"), Channel: in.Name}
			ch.About, ch.Content = in.about(), in.Content
			return nil
		},
		created: func(ch *catalogue.Channel) *catalogue.Created { return &ch.Created },
		version: func(ch *catalogue.Channel) *int64 { return &ch.Version },
	}
}

func (s *Server) publishers() kind[catalogue.Publisher, publisherInput] {
	c := s.Storage.Catalogue
	input := func(p catalogue.Publisher) publisherInput {
		return publisherInput{aboutOf(p.Publisher, p.About), names(p.Accounts)}
	}
	return kind[catalogue.Publisher, publisherInput]{
		what: "publisher",
		list: func(ctx context.Context, r *http.Request, p catalogue.Page) ([]catalogue.Publisher, error) {
			return c.ListPublishers(ctx, pathChannel(r), p)
		},
		get: func(ctx context.Context, r *http.Request, name string) (catalogue.Publisher, error) {
			return c.GetPublisher(ctx, model.PublisherRef{ChannelRef: pathChannel(r), Publisher: name})
		},
		create: c.CreatePublisher,
		update: c.UpdatePublisher,
		name:   func(p catalogue.Publisher) string { return p.Publisher },
		input:  input,
		show: func(p catalogue.Publisher) any {
			return struct {
				publisherInput
				createdJSON
			}{input(p), origin(p.Created)}
		},
		set: func(r *http.Request, p *catalogue.Publisher, in publisherInput) (err error) {
			p.PublisherRef = model.PublisherRef{ChannelRef: pathChannel(r), Publisher: in.Name}
			p.About = in.about()
			p.Accounts, err = accounts(in.Accounts)
			return err
		},
		created: func(p *catalogue.Publisher) *catalogue.Created { return &p.Created },
		version: func(p *catalogue.Publisher) *int64 { return &p.Version },
	}
}

func (s *Server) subscriptions() kind[catalogue.Subscription, subscriptionInput] {
	c := s.Storage.Catalogue
	input := func(p catalogue.Subscription) subscriptionInput {
		return subscriptionInput{aboutOf(p.Subscription, p.About), p.Depends, p.Queue, names(p.Accounts)}
	}
	return kind[catalogue.Subscription, subscriptionInput]{
		what: "subscription",
		list: func(ctx context.Context, r *http.Request, p catalogue.Page) ([]catalogue.Subscription, error) {
			return c.ListSubscriptions(ctx, pathChannel(r), p)
		},
		get: func(ctx context.Context, r *http.Request, name string) (catalogue.Subscription, error) {
			return c.GetSubscription(ctx, model.SubscriptionRef{ChannelRef: pathChannel(r), Subscription: name})
		},
		create: c.CreateSubscription,
		update: c.UpdateSubscription,
		name:   func(p catalogue.Subscription) string { return p.Subscription },
		input:  input,
		show: func(p catalogue.Subscription) any {
			return struct {
				subscriptionInput
				Channel         string  `json:"channel"`
				ClaimedMessages int64   `json:"claimed_messages"`
				PendingMessages int64   `json:"pending_messages"`
				PendingBytes    int64   `json:"pending_bytes"`
				OldestPending   *string `json:"oldest_pending"`
				createdJSON
			}{input(p), p.ChannelRef.String(), p.Backlog.Claimed, p.Backlog.Messages, p.Backlog.Bytes, stampOrNull(p.Backlog.Oldest), origin(p.Created)}
		},
		set: func(r *http.Request, p *catalogue.Subscription, in subscriptionInput) (err error) {
			p.SubscriptionRef = model.SubscriptionRef{ChannelRef: pathChannel(r), Subscription: in.Name}
			p.About, p.Depends, p.Queue = in.about(), in.Depends, in.Queue
			p.Accounts, err = accounts(in.Accounts)
			return err
		},
		created: func(p *catalogue.Subscription) *catalogue.Created { return &p.Created },
		version: func(p *catalogue.Subscription) *int64 { return &p.Version },
	}
}

// Credentials

type credentialInput struct {
	Type        string `json:"type"`
	Title       string `json:"title"`
	Certificate string `json:"certificate"` // PEM
	CA          string `json:"ca"`
	Subject     string `json:"subject"`
	DNSName     string `json:"dns_name"`
}

// showCredential describes a credential, leaving out whatever does not apply.
func showCredential(k catalogue.Credential) map[string]any {
	out := map[string]any{"id": k.ID, "type": "secret", "title": k.Title, "created": stamp(k.Created.At), "created_by": k.Created.By}
	if c := k.Certificate; c != nil {
		out["type"] = "certificate"
		out["certificate_expires"] = stampOrNull(c.Expires)
		if c.Pinned != nil {
			out["certificate"] = certs.EncodePEM(c.Pinned)
		}
		for name, v := range map[string]string{"ca": c.CA, "subject": c.Subject, "dns_name": c.DNSName} {
			if v != "" {
				out[name] = v
			}
		}
	}
	return out
}

// certificate turns a client's description of a certificate into a record.
func (s *Server) certificate(in credentialInput) (*catalogue.Certificate, error) {
	c := &catalogue.Certificate{CA: in.CA}
	if in.Certificate != "" {
		parsed, err := certs.ParsePinned(in.Certificate, s.Storage.Now())
		if err != nil {
			return nil, model.InvalidField("certificate", "%v", err)
		}
		c.Pinned, c.KeyHash, c.Expires = parsed.Raw, certs.KeyHash(parsed), parsed.NotAfter
	}
	if in.CA != "" && !s.Authorities.Known(in.CA) {
		return nil, model.InvalidField("ca", "there is no CA called %q among client_cas in the server's configuration", in.CA)
	}
	if in.Subject != "" {
		var err error
		if c.Subject, err = certs.ParseSubject(in.Subject); err != nil {
			return nil, model.InvalidField("subject", "%v", err)
		}
	}
	if in.DNSName != "" {
		c.DNSName = strings.ToLower(in.DNSName)
		if !dnsName.MatchString(c.DNSName) {
			return nil, model.InvalidField("dns_name", "%q is not a DNS name in full, without wildcards", in.DNSName)
		}
	}
	return c, nil
}

var dnsName = regexp.MustCompile(`^[a-z0-9_]([a-z0-9_-]*[a-z0-9])?(\.[a-z0-9_]([a-z0-9_-]*[a-z0-9])?)*$`)

func myself(_ *http.Request, by caller) model.AccountRef { return by.AccountRef }

func accountInPath(r *http.Request, _ caller) model.AccountRef {
	return model.AccountRef{Group: r.PathValue("group"), Account: r.PathValue("account")}
}

// credentials adds the handlers for the credentials of the account that whose
// returns.
func (s *Server) credentials(add registrar, path string, limit func(accountHandler) accountHandler, whose func(*http.Request, caller) model.AccountRef) {
	add("GET "+path, limit(func(w http.ResponseWriter, r *http.Request, by caller) error {
		credentials, err := s.Storage.Catalogue.ListCredentials(r.Context(), whose(r, by))
		if err != nil {
			return err
		}
		out := []any{}
		for _, c := range credentials {
			out = append(out, showCredential(c))
		}
		s.json(w, http.StatusOK, out)
		return nil
	}))
	add("POST "+path, limit(func(w http.ResponseWriter, r *http.Request, by caller) error {
		fields, err := readObject(w, r, "application/json")
		if err != nil {
			return err
		}
		in, err := decode[credentialInput]("credential", fields)
		if err != nil {
			return err
		}
		if in.Type != "secret" && in.Type != "certificate" {
			return model.InvalidField("type", `type must be "secret" or "certificate"`)
		}
		if strings.TrimSpace(in.Title) == "" {
			return model.InvalidField("title", "title is required, so that you know which one to revoke")
		}
		if in.Type == "secret" {
			if in.Certificate+in.CA+in.Subject+in.DNSName != "" {
				return model.InvalidField("type", "a secret has nothing to do with certificates")
			}
			c, secret, err := s.Storage.NewSecret(r.Context(), whose(r, by), in.Title, by.String())
			if err != nil {
				return err
			}
			out := showCredential(c)
			out["secret"] = secret
			s.json(w, http.StatusCreated, out)
			return nil
		}

		// Certificates are not secret. Whoever could register one that is not
		// their own would receive what its owner sends.
		if !by.Administrator {
			return fmt.Errorf("%w: only an administrator can register a certificate", model.ErrForbidden)
		}
		c, err := s.certificate(in)
		if err != nil {
			return err
		}
		k, err := s.Storage.AddCertificate(r.Context(), whose(r, by), in.Title, by.String(), c)
		if err != nil {
			return err
		}
		s.json(w, http.StatusCreated, showCredential(k))
		return nil
	}))
	add("DELETE "+path+"/{credential}", limit(func(w http.ResponseWriter, r *http.Request, by caller) error {
		if err := s.Storage.Catalogue.RevokeCredential(r.Context(), whose(r, by), r.PathValue("credential")); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
}

func (s *Server) whoAmI(w http.ResponseWriter, r *http.Request, by caller) error {
	roles, err := s.Storage.Catalogue.Roles(r.Context(), by.AccountRef)
	if err != nil {
		return err
	}
	type role struct {
		Role string `json:"role"`
		On   string `json:"on"`
	}
	out := struct {
		Account       string         `json:"account"`
		Kind          catalogue.Kind `json:"kind"`
		Method        string         `json:"method"`
		Administrator bool           `json:"administrator"`
		Roles         []role         `json:"roles"`
	}{by.String(), by.Kind, by.method, by.Administrator, []role{}}
	for _, r := range roles {
		out.Roles = append(out.Roles, role(r))
	}
	s.json(w, http.StatusOK, out)
	return nil
}
