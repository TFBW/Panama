package api

import (
	"bytes"
	"cmp"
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
	errMustChange  = errors.New("first choose a password of your own, because this one is temporary")
)

// kind is a kind of record. R is the record, and I is the part of it that
// clients can set.
type kind[R, I any] struct {
	what   string
	read   limiter // who may see these; nil for everybody
	write  limiter // who may create and change them
	add    limiter // who else may create them; nil for nobody
	list   func(context.Context, *http.Request, catalogue.Page) ([]R, error)
	get    func(ctx context.Context, r *http.Request, name string) (R, error)
	create func(context.Context, R) error
	update func(context.Context, R, catalogue.Created) error

	defaults I               // for fields that a client leaves out or sets to null
	initial  func(asked I) I // if a new record starts with anything else, depending on what is asked for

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

// limiter limits who may use a handler.
type limiter func(accountHandler) accountHandler

// manager limits a handler to those who manage the group in the path.
func (s *Server) manager(h accountHandler) accountHandler {
	return func(w http.ResponseWriter, r *http.Request, by caller) error {
		group := r.PathValue("group")
		if ok, err := s.Storage.Catalogue.Manages(r.Context(), by.AccountRef, group); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("%w: only a channel manager of %s, or an administrator, can do this", model.ErrForbidden, group)
		}
		return h(w, r, by)
	}
}

// subscriber limits a handler to those who may add a subscription to a channel:
// managers of its group, or anybody if the channel is open.
func (s *Server) subscriber(h accountHandler) accountHandler {
	managed := s.manager(h)
	return func(w http.ResponseWriter, r *http.Request, by caller) error {
		if ch, err := s.Storage.Catalogue.GetChannel(r.Context(), pathChannel(r)); err != nil {
			return err
		} else if ch.Open {
			return h(w, r, by)
		}
		return managed(w, r, by)
	}
}

type registrar func(pattern string, h accountHandler)

// register adds the handlers for a kind of record. Its list and its items may
// belong to different multiplexers.
func register[R, I any](s *Server, k kind[R, I], lists registrar, list string, items registrar, item string) {
	reader := func(h accountHandler) accountHandler {
		if k.read != nil {
			return k.read(h)
		}
		return h
	}
	last := item[strings.LastIndex(item, "{")+1 : strings.LastIndex(item, "}")]

	reply := func(w http.ResponseWriter, status int, record R) {
		w.Header().Set("ETag", strconv.Quote(strconv.FormatInt(*k.version(&record), 10)))
		s.json(w, status, k.show(record))
	}

	lists("GET "+list, reader(func(w http.ResponseWriter, r *http.Request, _ caller) error {
		page, err := pageOf(r)
		if err != nil {
			return err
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

	add := k.write
	if k.add != nil {
		add = k.add
	}
	lists("POST "+list, add(func(w http.ResponseWriter, r *http.Request, by caller) error {
		body, err := readObject(w, r, "application/json")
		if err != nil {
			return err
		}
		in, err := decode(k.what, k.defaults, body, k.defaults)
		if err == nil && k.initial != nil {
			in, err = decode(k.what, k.initial(in), body, k.defaults)
		}
		if err != nil {
			return err
		}
		var record R
		if err := k.set(r, &record, in); err != nil {
			return err
		}
		*k.created(&record) = s.now(by)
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

	items("PATCH "+item, k.write(func(w http.ResponseWriter, r *http.Request, by caller) error {
		match := r.Header.Get("If-Match")
		if match == "" {
			return errNoVersion
		}
		patch, err := readObject(w, r, "application/merge-patch+json", "application/json")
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
		in, err := decode(k.what, k.input(record), patch, k.defaults)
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
		if err := k.update(r.Context(), record, s.now(by)); err != nil {
			return err
		}
		if record, err = k.get(r.Context(), r, name); err != nil {
			return err
		}
		reply(w, http.StatusOK, record)
		return nil
	}))
}

// pageOf says which part of a list a request is for.
func pageOf(r *http.Request) (catalogue.Page, error) {
	page := catalogue.Page{After: r.URL.Query().Get("after"), Limit: defaultLimit}
	if l := r.URL.Query().Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxLimit {
			return page, &badRequest{"limit", fmt.Sprintf("limit must be from 1 to %d", maxLimit)}
		}
		page.Limit = n
	}
	return page, nil
}

// now is who is doing something, and when.
func (s *Server) now(by caller) catalogue.Created {
	return catalogue.Created{At: s.Storage.Now(), By: by.String()}
}

// json sends a reply that is always JSON.
func (s *Server) json(w http.ResponseWriter, status int, v any) {
	s.send(w, status, "", v)
}

// readObject reads the JSON object in the body of a request, which must say that
// it is of one of these types. The first is the one to recommend.
func readObject(w http.ResponseWriter, r *http.Request, types ...string) (fields, error) {
	// Insisting on the type stops a web page from sending one of these with an
	// ordinary form.
	if got, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); !slices.Contains(types, got) {
		return nil, &badRequest{"Content-Type", fmt.Sprintf("the body must be JSON, sent with the header Content-Type: %s", types[0])}
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRecord))
	if err != nil {
		return nil, &badRequest{"", fmt.Sprintf("the body could not be read: %v", err)}
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var out fields
	if err := d.Decode(&out); err != nil || out == nil {
		return nil, &badRequest{"", "the body is not a JSON object"}
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, &badRequest{"", "there is something after the JSON object in the body"}
	}
	return out, nil
}

type fields = map[string]any

// object turns v into JSON and back, to see it as a client would.
func object(v any) (out fields, err error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	return out, d.Decode(&out)
}

// merge changes some fields as a JSON merge patch says: objects field by field,
// and anything else as a whole. A null puts back the default. Only fields that
// have a default are allowed, so that a mistake is not ignored.
func merge(what, prefix string, to, patch, defaults fields) error {
	for _, f := range slices.Sorted(maps.Keys(patch)) {
		usual, ok := defaults[f]
		if !ok {
			return model.InvalidField(prefix+f, "%q is not something that can be set on a %s, at least in this version", prefix+f, what)
		}
		inner, isObject := patch[f].(fields)
		usualInner, hasInner := usual.(fields)
		switch {
		case patch[f] == nil:
			to[f] = usual
		case isObject && hasInner:
			if err := merge(what, prefix+f+".", to[f].(fields), inner, usualInner); err != nil {
				return err
			}
		default:
			to[f] = patch[f]
		}
	}
	return nil
}

// decode applies a client's fields to what is there already, which it does not
// change.
func decode[I any](what string, from I, patch fields, defaults I) (in I, err error) {
	to, err := object(from)
	if err != nil {
		return in, err
	}
	usual, err := object(defaults)
	if err != nil {
		return in, err
	}
	if err := merge(what, "", to, patch, usual); err != nil {
		return in, err
	}
	b, err := json.Marshal(to)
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
	BelievedFrom []string       `json:"believed_from"`
	Disabled     bool           `json:"disabled"`
}

type channelInput struct {
	aboutInput
	Content   string          `json:"content"`
	Retention retentionJSON   `json:"retention"`
	Naming    namingJSON      `json:"naming"`
	Access    string          `json:"access"`
	MaxFile   *int64          `json:"max_file_bytes"`
	Stage     catalogue.Stage `json:"stage"`
	Notice    string          `json:"notice"`
}

type namingJSON struct {
	Pattern    *string `json:"pattern"`
	Template   *string `json:"template"`
	Duplicates string  `json:"duplicates"`
	TimeZone   string  `json:"time_zone"`
}

const (
	allow, refuse = "allow", "refuse"
	open, managed = "open", "managed"
)

func orNull(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// choose returns whether a setting has the first of its two values.
func choose(field, value, yes, no string) (bool, error) {
	if value != yes && value != no {
		return false, model.InvalidField(field, "%s must be %s or %s", field, yes, no)
	}
	return value == yes, nil
}

func pick(yes bool, a, b string) string {
	if yes {
		return a
	}
	return b
}

func namingOf(n catalogue.Naming) namingJSON {
	return namingJSON{orNull(n.Pattern), orNull(n.Template), pick(n.Unique, refuse, allow), cmp.Or(n.TimeZone, "UTC")}
}

func (n namingJSON) naming() (out catalogue.Naming, err error) {
	if n.Pattern != nil {
		out.Pattern = *n.Pattern
	}
	if n.Template != nil {
		out.Template = *n.Template
	}
	out.TimeZone = n.TimeZone
	out.Unique, err = choose("naming.duplicates", n.Duplicates, refuse, allow)
	return out, err
}

type retentionJSON struct {
	MinDays        int      `json:"min_days"`
	MaxDays        *int     `json:"max_days"`
	AlertAfterDays *float64 `json:"alert_after_days"`
}

type publisherInput struct {
	aboutInput
	Accounts    []string `json:"accounts"`
	ExpectedGap *float64 `json:"expected_gap_hours"`
}

type subscriptionInput struct {
	aboutInput
	Depends  string   `json:"depends"`
	Queue    bool     `json:"queue"`
	Backlog  bool     `json:"backlog"`
	Courtesy bool     `json:"courtesy"`
	ReviewBy *string  `json:"review_by"`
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
		what:  "group",
		write: administrator,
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
		return accountInput{a.Account, a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, append([]string{}, a.BelievedFrom...), a.Disabled}
	}
	return kind[catalogue.Account, accountInput]{
		what:  "account",
		write: administrator,
		read:  s.manager,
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
				Group         string  `json:"group"`
				Administrator bool    `json:"administrator"`
				LastSeen      *string `json:"last_seen"`
				createdJSON
			}{input(a), a.Group, a.Administrator, stampOrNull(a.LastSeen), origin(a.Created)}
		},
		set: func(r *http.Request, a *catalogue.Account, in accountInput) error {
			a.AccountRef = model.AccountRef{Group: r.PathValue("group"), Account: in.Name}
			a.Title, a.Kind, a.Team, a.Contact, a.StagingQuota, a.BelievedFrom, a.Disabled = in.Title, in.Kind, in.Team, in.Contact, in.StagingQuota, in.BelievedFrom, in.Disabled
			if len(a.BelievedFrom) == 0 {
				a.BelievedFrom = nil
			}
			return nil
		},
		created: func(a *catalogue.Account) *catalogue.Created { return &a.Created },
		version: func(a *catalogue.Account) *int64 { return &a.Version },
	}
}

func (s *Server) channels() kind[catalogue.Channel, channelInput] {
	c := s.Storage.Catalogue
	input := func(ch catalogue.Channel) channelInput {
		return channelInput{aboutOf(ch.Channel, ch.About), ch.Content, retentionJSON(ch.Retention), namingOf(ch.Naming), pick(ch.Open, open, managed), ch.MaxFile, ch.Stage, ch.Notice}
	}
	return kind[catalogue.Channel, channelInput]{
		what:     "channel",
		write:    s.manager,
		defaults: channelInput{Retention: retentionJSON(catalogue.DefaultRetention), Naming: namingOf(catalogue.Naming{}), Access: managed, Stage: catalogue.Active},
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
		set: func(r *http.Request, ch *catalogue.Channel, in channelInput) (err error) {
			ch.ChannelRef = model.ChannelRef{Group: r.PathValue("group"), Channel: in.Name}
			ch.About, ch.Content, ch.Retention = in.about(), in.Content, catalogue.Retention(in.Retention)
			ch.Stage, ch.Notice, ch.MaxFile = in.Stage, in.Notice, in.MaxFile
			if ch.Open, err = choose("access", in.Access, open, managed); err != nil {
				return err
			}
			ch.Naming, err = in.Naming.naming()
			return err
		},
		created: func(ch *catalogue.Channel) *catalogue.Created { return &ch.Created },
		version: func(ch *catalogue.Channel) *int64 { return &ch.Version },
	}
}

func publisherFields(p catalogue.Publisher) publisherInput {
	return publisherInput{aboutOf(p.Publisher, p.About), names(p.Accounts), p.ExpectedGapHours}
}

func (s *Server) showPublisher(p catalogue.Publisher) any {
	return struct {
		publisherInput
		Overdue       bool    `json:"overdue"`
		LastPublished *string `json:"last_published"`
		Ended         *string `json:"ended"`
		createdJSON
	}{publisherFields(p), p.Overdue(s.Storage.Now()), stampOrNull(p.LastPublished), stampOrNull(p.Ended), origin(p.Created)}
}

func subscriptionFields(p catalogue.Subscription) subscriptionInput {
	return subscriptionInput{aboutInput: aboutOf(p.Subscription, p.About), Depends: p.Depends, Queue: p.Queue, Backlog: p.Earlier, Courtesy: p.Courtesy, ReviewBy: dateOrNull(p.ReviewBy), Accounts: names(p.Accounts)}
}

func (s *Server) showSubscription(p catalogue.Subscription) any {
	now := s.Storage.Now()
	var silenced *string // only while it lasts
	if p.Silenced(now) {
		silenced = stampOrNull(p.SilencedUntil)
	}
	return struct {
		subscriptionInput
		Channel          string           `json:"channel"`
		Health           catalogue.Health `json:"health"`
		PendingMessages  int64            `json:"pending_messages"`
		PendingBytes     int64            `json:"pending_bytes"`
		OldestPending    *string          `json:"oldest_pending"`
		ClaimedMessages  int64            `json:"claimed_messages"`
		LastSeen         *string          `json:"last_seen"`
		LastFetched      *string          `json:"last_fetched"`
		LastAcknowledged *string          `json:"last_acknowledged"`
		MissedMessages   int64            `json:"missed_messages"`
		LastMissed       *string          `json:"last_missed"`
		SilencedUntil    *string          `json:"silenced_until"`
		Ended            *string          `json:"ended"`
		createdJSON
	}{subscriptionFields(p), p.ChannelRef.String(), p.Health(now),
		p.Backlog.Messages, p.Backlog.Bytes, stampOrNull(p.WaitingSince()), p.Backlog.Claimed,
		stampOrNull(p.Activity.LastSeen()), stampOrNull(p.Activity.Fetched), stampOrNull(p.Activity.Acknowledged),
		p.Activity.Misses, stampOrNull(p.Activity.Missed), silenced, stampOrNull(p.Ended), origin(p.Created)}
}

func dateOrNull(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.DateOnly)
	return &s
}

func parseDate(s *string) (time.Time, error) {
	if s == nil {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.DateOnly, *s)
	if err != nil || t.Year() < 2000 {
		return t, model.InvalidField("review_by", "%q is not a date such as 2027-12-31", *s)
	}
	return t, nil
}

func (s *Server) publishers() kind[catalogue.Publisher, publisherInput] {
	c := s.Storage.Catalogue
	return kind[catalogue.Publisher, publisherInput]{
		what:  "publisher",
		write: s.manager,
		list: func(ctx context.Context, r *http.Request, p catalogue.Page) ([]catalogue.Publisher, error) {
			return c.ListPublishers(ctx, pathChannel(r), p)
		},
		get: func(ctx context.Context, r *http.Request, name string) (catalogue.Publisher, error) {
			return c.GetPublisher(ctx, model.PublisherRef{ChannelRef: pathChannel(r), Publisher: name})
		},
		create: c.CreatePublisher,
		update: c.UpdatePublisher,
		name:   func(p catalogue.Publisher) string { return p.Publisher },
		input:  publisherFields,
		show:   s.showPublisher,
		set: func(r *http.Request, p *catalogue.Publisher, in publisherInput) (err error) {
			p.PublisherRef = model.PublisherRef{ChannelRef: pathChannel(r), Publisher: in.Name}
			p.About, p.ExpectedGapHours = in.about(), in.ExpectedGap
			p.Accounts, err = accounts(in.Accounts)
			return err
		},
		created: func(p *catalogue.Publisher) *catalogue.Created { return &p.Created },
		version: func(p *catalogue.Publisher) *int64 { return &p.Version },
	}
}

func (s *Server) subscriptions() kind[catalogue.Subscription, subscriptionInput] {
	c := s.Storage.Catalogue
	return kind[catalogue.Subscription, subscriptionInput]{
		what:  "subscription",
		write: s.manager,
		add:   s.subscriber,
		list: func(ctx context.Context, r *http.Request, p catalogue.Page) ([]catalogue.Subscription, error) {
			return c.ListSubscriptions(ctx, pathChannel(r), p)
		},
		get: func(ctx context.Context, r *http.Request, name string) (catalogue.Subscription, error) {
			return c.GetSubscription(ctx, model.SubscriptionRef{ChannelRef: pathChannel(r), Subscription: name})
		},
		create: func(ctx context.Context, p catalogue.Subscription) error {
			// Whoever does not manage the channel can sign up nobody else.
			if by, err := model.ParseAccountRef(p.Created.By); err != nil {
				return err
			} else if ok, err := c.Manages(ctx, by, p.Group); err != nil {
				return err
			} else if !ok && !slices.Equal(p.Accounts, []model.AccountRef{by}) {
				return fmt.Errorf("%w: you can subscribe only yourself, so accounts must be [\"%s\"]", model.ErrForbidden, by)
			}
			return c.CreateSubscription(ctx, p)
		},
		initial: func(asked subscriptionInput) subscriptionInput {
			if asked.Courtesy {
				return subscriptionInput{} // nobody needs to be asked about it every year
			}
			return subscriptionInput{ReviewBy: dateOrNull(s.Storage.NextReview())}
		},
		update: c.UpdateSubscription,
		name:   func(p catalogue.Subscription) string { return p.Subscription },
		input:  subscriptionFields,
		show:   s.showSubscription,
		set: func(r *http.Request, p *catalogue.Subscription, in subscriptionInput) (err error) {
			p.SubscriptionRef = model.SubscriptionRef{ChannelRef: pathChannel(r), Subscription: in.Name}
			p.About, p.Depends, p.Queue, p.Earlier, p.Courtesy = in.about(), in.Depends, in.Queue, in.Backlog, in.Courtesy
			if p.ReviewBy, err = parseDate(in.ReviewBy); err != nil {
				return err
			}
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
	out := map[string]any{"id": k.ID, "type": "secret", "title": k.Title, "created": stamp(k.Created.At), "created_by": k.Created.By, "last_used": stampOrNull(k.LastUsed)}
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
func (s *Server) credentials(add registrar, path string, limit limiter, whose func(*http.Request, caller) model.AccountRef) {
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
	// Whoever only says who they are cannot change what proves it. Otherwise a
	// moment on the right network would be enough to get in from anywhere.
	proven := func(h accountHandler) accountHandler {
		return limit(func(w http.ResponseWriter, r *http.Request, by caller) error {
			if by.method == "stated" {
				return fmt.Errorf("%w: prove who you are to do that, with a secret or a certificate; an administrator can make the first one", model.ErrForbidden)
			}
			return h(w, r, by)
		})
	}
	add("POST "+path, proven(func(w http.ResponseWriter, r *http.Request, by caller) error {
		body, err := readObject(w, r, "application/json")
		if err != nil {
			return err
		}
		in, err := decode("credential", credentialInput{}, body, credentialInput{})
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
	add("DELETE "+path+"/{credential}", proven(func(w http.ResponseWriter, r *http.Request, by caller) error {
		if err := s.Storage.Catalogue.RevokeCredential(r.Context(), whose(r, by), r.PathValue("credential"), s.now(by)); err != nil {
			return err
		}
		w.WriteHeader(http.StatusNoContent)
		return nil
	}))
}

func (s *Server) whoAmI(w http.ResponseWriter, r *http.Request, by caller) error {
	return s.showCaller(w, r, by, http.StatusOK)
}

func (s *Server) showCaller(w http.ResponseWriter, r *http.Request, by caller, status int) error {
	roles, err := s.rolesOf(r.Context(), by.AccountRef)
	if err != nil {
		return err
	}
	out := struct {
		Account       string         `json:"account"`
		Kind          catalogue.Kind `json:"kind"`
		Method        string         `json:"method"`
		Administrator bool           `json:"administrator"`
		MustChange    bool           `json:"password_change_required"`
		Roles         []roleJSON     `json:"roles"`
	}{by.String(), by.Kind, by.method, by.Administrator, by.mustChange, roles}
	s.json(w, status, out)
	return nil
}

type roleJSON struct {
	Role string `json:"role"`
	On   string `json:"on"`
}

func (s *Server) rolesOf(ctx context.Context, a model.AccountRef) ([]roleJSON, error) {
	roles, err := s.Storage.Catalogue.Roles(ctx, a)
	out := []roleJSON{}
	for _, r := range roles {
		out = append(out, roleJSON(r))
	}
	return out, err
}

// accountRoles shows everything that an account has a part in, which is what
// would suffer if it were disabled.
func (s *Server) accountRoles(w http.ResponseWriter, r *http.Request, by caller) error {
	roles, err := s.rolesOf(r.Context(), accountInPath(r, by))
	if err != nil {
		return err
	}
	s.json(w, http.StatusOK, roles)
	return nil
}
