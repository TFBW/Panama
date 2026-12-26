// Package apply makes a server match a file that describes groups, accounts,
// channels, publishers and subscriptions.
package apply

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/TFBW/Panama/internal/model"
)

// record is one thing in the file: its own fields, and what it contains.
type record struct {
	name   string
	line   int
	fields map[string]any
	inside map[string][]record

	certificates []certificate // of an account
	certified    bool          // whether the file mentions certificates, even if there are none
}

// certificate is one of those that can identify an account.
type certificate struct {
	line   int
	fields map[string]any
}

// sections says what each kind of thing can contain.
var sections = map[string][]string{
	"groups":        {"accounts", "channels"},
	"channels":      {"publishers", "subscriptions"},
	"accounts":      nil,
	"publishers":    nil,
	"subscriptions": nil,
}

// parse reads a file. It checks the structure only. The server knows which
// fields there are and what they may contain, and it is asked.
func parse(r io.Reader) ([]record, error) {
	d := yaml.NewDecoder(r)
	var doc yaml.Node
	if err := d.Decode(&doc); errors.Is(err, io.EOF) {
		return nil, errors.New("the file is empty")
	} else if err != nil {
		return nil, err
	}
	if err := d.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return nil, errors.New("the file must have only one YAML document")
	}
	top, err := entries(doc.Content[0], "the file")
	if err != nil {
		return nil, err
	}
	for _, e := range top {
		if e.key.Value != "groups" {
			return nil, fmt.Errorf("line %d: expected only \"groups\" here, not %q", e.key.Line, e.key.Value)
		}
	}
	if len(top) == 0 {
		return nil, errors.New("the file has no groups")
	}
	return parseRecords("groups", top[0].value)
}

func parseRecords(section string, n *yaml.Node) (out []record, err error) {
	es, err := entries(n, section)
	if err != nil {
		return nil, err
	}
	for _, e := range es {
		r := record{name: e.key.Value, line: e.key.Line, fields: map[string]any{}, inside: map[string][]record{}}
		if err := model.CheckName(r.name); err != nil {
			return nil, fmt.Errorf("line %d: %w", r.line, err)
		}
		fields, err := entries(e.value, r.name)
		if err != nil {
			return nil, err
		}
		for _, f := range fields {
			switch key := f.key.Value; {
			case key == "name":
				return nil, fmt.Errorf("line %d: the name is already given, as %q", f.key.Line, r.name)
			case section == "accounts" && key == "certificates":
				r.certified = true
				if r.certificates, err = parseCertificates(f.value); err != nil {
					return nil, err
				}
			case slices.Contains(sections[section], key):
				if r.inside[key], err = parseRecords(key, f.value); err != nil {
					return nil, err
				}
			default:
				if r.fields[key], err = value(f.value, 0); err != nil {
					return nil, err
				}
			}
		}
		out = append(out, r)
	}
	return out, nil
}

func parseCertificates(n *yaml.Node) (out []certificate, err error) {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil, nil
	}
	if n.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("line %d: certificates must be a list", n.Line)
	}
	for _, c := range n.Content {
		es, err := entries(c, "a certificate")
		if err != nil {
			return nil, err
		}
		k := certificate{line: c.Line, fields: map[string]any{}}
		for _, e := range es {
			if k.fields[e.key.Value], err = value(e.value, 0); err != nil {
				return nil, err
			}
		}
		if _, ok := k.fields["type"]; ok {
			return nil, fmt.Errorf("line %d: these are all certificates, so do not give a type", c.Line)
		}
		out = append(out, k)
	}
	return out, nil
}

type entry struct{ key, value *yaml.Node }

// entries returns what is in a mapping. Nothing at all is an empty one.
func entries(n *yaml.Node, what string) (out []entry, err error) {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil, nil
	}
	if n.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("line %d: %s must contain names and values", n.Line, what)
	}
	seen := map[string]int{}
	for i := 0; i < len(n.Content); i += 2 {
		key := n.Content[i]
		if key.Kind != yaml.ScalarNode || key.Tag == "!!merge" {
			return nil, fmt.Errorf("line %d: expected a name", key.Line)
		}
		if first, ok := seen[key.Value]; ok {
			return nil, fmt.Errorf("line %d: %q is already on line %d", key.Line, key.Value, first)
		}
		seen[key.Value] = key.Line
		out = append(out, entry{key, n.Content[i+1]})
	}
	return out, nil
}

// value turns YAML into what the same thing would be in JSON. It counts how deep
// it is, because an alias can refer to something that contains it.
func value(n *yaml.Node, depth int) (any, error) {
	if depth++; depth > 20 {
		return nil, fmt.Errorf("line %d: this is nested too deeply", n.Line)
	}
	switch n.Kind {
	case yaml.AliasNode:
		return value(n.Alias, depth)
	case yaml.MappingNode:
		es, err := entries(n, "this")
		if err != nil {
			return nil, err
		}
		out := map[string]any{}
		for _, e := range es {
			if out[e.key.Value], err = value(e.value, depth); err != nil {
				return nil, err
			}
		}
		return out, nil
	case yaml.SequenceNode:
		out := []any{}
		for _, c := range n.Content {
			v, err := value(c, depth)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	switch n.Tag {
	case "!!null", "!!bool", "!!int", "!!float":
		var v any
		err := n.Decode(&v)
		return v, err
	}
	return n.Value, nil // text; also dates, which JSON does not have
}

func sorted(m map[string]any) []string { return slices.Sorted(maps.Keys(m)) }
