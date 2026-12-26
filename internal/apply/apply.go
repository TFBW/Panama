package apply

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/certs"
	"github.com/TFBW/Panama/internal/client"
)

// Result counts what Apply did, or would do.
type Result struct {
	Created, Changed, Unchanged int
	Unlisted                    []Unlisted
}

// Unlisted is something that the server has and the file does not.
type Unlisted struct {
	What string // such as "channel isp-ops/logs"

	// StillRegistered is for a certificate of an account whose certificates the file
	// does list. Whoever wrote the file may well think that this one is gone,
	// such as when they corrected it: that adds another, and changes nothing
	// about the old one, which can still let its owner in.
	StillRegistered bool
}

// applier is one run.
type applier struct {
	*client.Client
	ctx    context.Context
	out    io.Writer
	dry    bool
	absent map[string]bool // paths that a dry run would have created
	Result
}

// Apply makes the server match a file. It creates what does not exist, and
// changes only the fields that the file mentions. Whatever is on the server but
// not in the file is left alone, and is in the result. If dry is true, Apply only says
// what it would do.
//
// It stops at the first problem. Nothing is undone, but it is safe to correct
// the file and run it again.
func Apply(ctx context.Context, c *client.Client, file io.Reader, dry bool, out io.Writer) (Result, error) {
	groups, err := parse(file)
	if err != nil {
		return Result{}, err
	}
	a := &applier{Client: c, ctx: ctx, out: out, dry: dry, absent: map[string]bool{}}
	err = a.run(groups)
	return a.Result, err
}

func (a *applier) run(groups []record) error {
	// An account may have a role in any group's channels, so every account must
	// exist before the first publisher or subscription.
	for _, g := range groups {
		if err := a.record("group", g.name, "/v1/-/groups", "/v1/"+g.name+"/-", g); err != nil {
			return err
		}
	}
	for _, g := range groups {
		admin := "/v1/" + g.name + "/-"
		for _, r := range g.inside["accounts"] {
			if err := a.record("account", g.name+"/"+r.name, admin+"/accounts", admin+"/accounts/"+r.name, r); err != nil {
				return err
			}
			if err := a.credentials(g.name+"/"+r.name, admin+"/accounts/"+r.name, r); err != nil {
				return err
			}
		}
	}
	for _, g := range groups {
		for _, ch := range g.inside["channels"] {
			path := "/v1/" + g.name + "/" + ch.name
			if err := a.record("channel", g.name+"/"+ch.name, "/v1/"+g.name+"/-/channels", path, ch); err != nil {
				return err
			}
			for _, k := range []string{"publisher", "subscription"} {
				for _, r := range ch.inside[k+"s"] {
					if err := a.record(k, g.name+"/"+ch.name+"/"+r.name, path+"/"+k+"s", path+"/"+k+"s/"+r.name, r); err != nil {
						return err
					}
				}
			}
		}
	}

	if err := a.unlisted("group", "", "/v1/-/groups", "", groups); err != nil {
		return err
	}
	for _, g := range groups {
		admin := "/v1/" + g.name + "/-"
		if err := a.unlisted("account", g.name+"/", admin+"/accounts", admin, g.inside["accounts"]); err != nil {
			return err
		}
		if err := a.unlisted("channel", g.name+"/", admin+"/channels", admin, g.inside["channels"]); err != nil {
			return err
		}
		for _, ch := range g.inside["channels"] {
			path := "/v1/" + g.name + "/" + ch.name
			for _, k := range []string{"publisher", "subscription"} {
				if err := a.unlisted(k, g.name+"/"+ch.name+"/", path+"/"+k+"s", path, ch.inside[k+"s"]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// record creates or changes one record.
func (a *applier) record(kind, name, list, item string, r record) error {
	wrap := func(err error) error { return fmt.Errorf("line %d: %s %s: %w", r.line, kind, name, err) }

	var current map[string]any
	etag, err := a.Do(a.ctx, "GET", item, "", nil, &current)
	if client.NotFound(err) {
		a.Created++
		if a.dry {
			a.absent[item] = true
		} else {
			r.fields["name"] = r.name
			if _, err := a.Do(a.ctx, "POST", list, "", r.fields, nil); err != nil {
				return wrap(err)
			}
		}
		fmt.Fprintf(a.out, "%s %s %s%s\n", a.verb("created"), kind, name, sharing(kind, r.fields))
		return nil
	} else if err != nil {
		return wrap(err)
	}

	if ended := text(current["ended"]); ended != "" {
		return wrap(fmt.Errorf("it ended at %s, so take it out of the file; its name cannot be used again", ended))
	}
	patch := map[string]any{}
	for f, v := range r.fields {
		if have, ok := current[f]; !ok || !equal(f, have, v) {
			patch[f] = v
		}
	}
	if len(patch) == 0 {
		a.Unchanged++
		return nil
	}
	a.Changed++
	if !a.dry {
		if _, err := a.Do(a.ctx, "PATCH", item, etag, patch, nil); err != nil {
			return wrap(err)
		}
	}
	fmt.Fprintf(a.out, "%s %s %s: %s\n", a.verb("changed"), kind, name, strings.Join(sorted(patch), ", "))
	return nil
}

// credentials registers an account's certificates. They cannot be changed, so
// they are recognised by what they are for, and not by their titles. Secrets
// have no place in a file, and are not mentioned.
func (a *applier) credentials(account, path string, r record) error {
	var have []map[string]any
	if !a.absent[path] {
		if _, err := a.Do(a.ctx, "GET", path+"/credentials", "", nil, &have); err != nil {
			return err
		}
	}
	have = slices.DeleteFunc(have, func(k map[string]any) bool { return k["type"] != "certificate" })
	for _, k := range r.certificates {
		what := fmt.Sprintf("certificate %q of account %s", text(k.fields["title"]), account)
		if i := slices.IndexFunc(have, func(h map[string]any) bool { return identity(h) == identity(k.fields) }); i >= 0 {
			have = slices.Delete(have, i, i+1)
			a.Unchanged++
			continue
		}
		if !a.dry {
			k.fields["type"] = "certificate"
			if _, err := a.Do(a.ctx, "POST", path+"/credentials", "", k.fields, nil); err != nil {
				return fmt.Errorf("line %d: %s: %w", k.line, what, err)
			}
		}
		a.Created++
		fmt.Fprintf(a.out, "%s %s\n", a.verb("created"), what)
	}
	for _, h := range have {
		a.Unlisted = append(a.Unlisted, Unlisted{fmt.Sprintf("certificate %q of account %s", text(h["title"]), account), r.certified})
	}
	return nil
}

func text(v any) string {
	s, _ := v.(string)
	return s
}

// identity is what a certificate is recognised by, in a form that is the same
// however it was written. Anything unacceptable is left for the server to refuse.
func identity(k map[string]any) [4]string {
	id := [4]string{text(k["certificate"]), text(k["ca"]), text(k["subject"]), strings.ToLower(text(k["dns_name"]))}
	if p, _ := pem.Decode([]byte(id[0])); p != nil {
		// The server knows it by its key, which it may keep when it is renewed.
		if c, err := x509.ParseCertificate(p.Bytes); err == nil {
			id[0] = fmt.Sprintf("%x", certs.KeyHash(c))
		}
	}
	if s, err := certs.ParseSubject(id[2]); err == nil {
		id[2] = s
	}
	return id
}

func (a *applier) verb(did string) string {
	if a.dry {
		return "would have " + did
	}
	return did
}

// sharing warns whoever expects each account of a subscription to have every file.
func sharing(kind string, fields map[string]any) string {
	if accounts, _ := fields["accounts"].([]any); kind == "subscription" && len(accounts) > 1 && fields["queue"] != true && fields["courtesy"] != true {
		return fmt.Sprintf(" (its %d accounts share one view: once one has acknowledged a file, it is gone for the others)", len(accounts))
	}
	return ""
}

// defaults are those that are not simply empty.
var defaults = map[string]any{
	"min_days":   catalogue.DefaultRetention.MinDays,
	"stage":      string(catalogue.Active),
	"access":     "managed",
	"duplicates": "allow",
	"time_zone":  "UTC",
	"naming":     map[string]any{"pattern": nil, "template": nil, "duplicates": nil, "time_zone": nil},
	"retention":  map[string]any{"min_days": nil, "max_days": nil, "alert_after_days": nil},
}

// equal compares a field's value on the server with that in the file. Of a
// field that has parts, it compares only those that the file mentions.
func equal(field string, have, want any) bool {
	if w, ok := want.(map[string]any); ok {
		if h, ok := have.(map[string]any); ok {
			for f, v := range w {
				if x, ok := h[f]; !ok || !equal(f, x, v) {
					return false
				}
			}
			return true
		}
	}
	if want == nil { // which means the default
		if usual, ok := defaults[field]; ok {
			return equal(field, have, usual)
		}
		return have == nil || have == "" || have == false
	}
	if field == "accounts" { // whose order means nothing
		have, want = inOrder(have), inOrder(want)
	}
	h, err1 := json.Marshal(have)
	w, err2 := json.Marshal(want)
	return err1 == nil && err2 == nil && string(h) == string(w)
}

func inOrder(v any) any {
	l, ok := v.([]any)
	if !ok {
		return v
	}
	l = slices.Clone(l)
	slices.SortFunc(l, func(a, b any) int { return strings.Compare(fmt.Sprint(a), fmt.Sprint(b)) })
	return l
}

// unlisted finds whatever the server has that the file does not. If parent
// is to be created, there is nothing in it yet.
func (a *applier) unlisted(kind, prefix, list, parent string, listed []record) error {
	if a.absent[parent] {
		return nil
	}
	items, err := a.List(a.ctx, list)
	if err != nil {
		return err
	}
	for _, i := range items {
		name := fmt.Sprint(i["name"])
		if text(i["ended"]) != "" {
			continue
		}
		if !slices.ContainsFunc(listed, func(r record) bool { return r.name == name }) {
			a.Unlisted = append(a.Unlisted, Unlisted{What: kind + " " + prefix + name})
		}
	}
	return nil
}
