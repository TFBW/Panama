package certs

import (
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Subjects are compared as text, in the form of RFC 4514 with the attributes in
// the order that "openssl x509 -subject -nameopt RFC2253" gives them. Go's own
// pkix.Name will not do: it forgets the order, and has no names for some
// attributes that are common in practice, such as DC.

var attributes = []struct{ oid, name string }{
	{"2.5.4.3", "CN"}, {"2.5.4.4", "SN"}, {"2.5.4.5", "serialNumber"}, {"2.5.4.6", "C"}, {"2.5.4.7", "L"}, {"2.5.4.8", "ST"},
	{"2.5.4.9", "street"}, {"2.5.4.10", "O"}, {"2.5.4.11", "OU"}, {"2.5.4.12", "title"}, {"2.5.4.42", "GN"},
	{"0.9.2342.19200300.100.1.1", "UID"}, {"0.9.2342.19200300.100.1.25", "DC"}, {"1.2.840.113549.1.9.1", "emailAddress"},
}

// attribute is one part of a name. A value that is not text is "#" and then the
// hexadecimal form of its encoding.
type attribute struct {
	oid, value string
	text       bool
}

func (a attribute) String() string {
	name := a.oid
	for _, k := range attributes {
		if k.oid == a.oid {
			name = k.name
		}
	}
	if !a.text {
		return name + "=" + a.value
	}
	var b strings.Builder
	b.WriteString(name + "=")
	for i := 0; i < len(a.value); i++ {
		c := a.value[i]
		switch {
		case strings.IndexByte(`"+,;<>\`, c) >= 0,
			c == '#' && i == 0, c == ' ' && (i == 0 || i == len(a.value)-1):
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < ' ' || c == 0x7f:
			fmt.Fprintf(&b, "\\%02X", c)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// format gives a name, whose parts are in the order of the text, its one form.
func format(rdns [][]attribute) string {
	var out []string
	for _, rdn := range rdns {
		var parts []string
		for _, a := range rdn {
			parts = append(parts, a.String())
		}
		slices.Sort(parts) // they are a set, so their order means nothing
		out = append(out, strings.Join(parts, "+"))
	}
	return strings.Join(out, ",")
}

// subject returns the subject of a certificate.
func subject(c *x509.Certificate) (string, error) {
	type pair struct {
		Type  asn1.ObjectIdentifier
		Value asn1.RawValue
	}
	type rdnSET []pair // the name tells asn1 that it is a set
	var raw []rdnSET
	if rest, err := asn1.Unmarshal(c.RawSubject, &raw); err != nil {
		return "", err
	} else if len(rest) > 0 {
		return "", errors.New("there is something after the subject")
	}
	var rdns [][]attribute
	for _, r := range slices.Backward(raw) { // the text is in the opposite order
		var rdn []attribute
		for _, p := range r {
			a := attribute{oid: p.Type.String(), value: "#" + hex.EncodeToString(p.Value.FullBytes)}
			var v any
			if _, err := asn1.Unmarshal(p.Value.FullBytes, &v); err == nil {
				if s, ok := v.(string); ok && utf8.ValidString(s) {
					a.value, a.text = s, true
				}
			}
			rdn = append(rdn, a)
		}
		rdns = append(rdns, rdn)
	}
	return format(rdns), nil
}

// ParseSubject checks a subject that somebody has typed, and returns it in the
// form used for comparison. It allows spaces around the punctuation.
func ParseSubject(s string) (string, error) {
	var rdns [][]attribute
	var rdn []attribute
	rest := s
	for {
		name, after, ok := strings.Cut(rest, "=")
		if !ok {
			return "", fmt.Errorf("expected something like CN=name at %q", rest)
		}
		a, end, err := parseValue(after)
		if err != nil {
			return "", err
		}
		if a.oid, err = parseType(strings.TrimSpace(name)); err != nil {
			return "", err
		}
		rdn = append(rdn, a)
		if end == len(after) || after[end] == ',' {
			rdns = append(rdns, rdn)
			rdn = nil
		}
		if end == len(after) {
			return format(rdns), nil
		}
		rest = after[end+1:]
	}
}

func parseType(name string) (string, error) {
	switch strings.ToUpper(name) { // other names in use
	case "E", "EMAIL":
		name = "emailAddress"
	case "S":
		name = "ST"
	}
	for _, k := range attributes {
		if strings.EqualFold(k.name, name) {
			return k.oid, nil
		}
	}
	arcs := strings.Split(name, ".")
	for _, arc := range arcs {
		if n, err := strconv.ParseUint(arc, 10, 32); err != nil || strconv.FormatUint(n, 10) != arc {
			return "", fmt.Errorf("%q is not a known part of a subject", name)
		}
	}
	if len(arcs) < 2 {
		return "", fmt.Errorf("%q is not a known part of a subject", name)
	}
	return name, nil
}

// parseValue reads a value, and returns where it ends: at a comma, a plus sign,
// or the end of s.
func parseValue(s string) (a attribute, end int, err error) {
	i := 0
	for i < len(s) && s[i] == ' ' {
		i++
	}
	isHex := i < len(s) && s[i] == '#'
	var v []byte
	keep := 0 // how much of v must survive the removal of spaces at the end
loop:
	for ; i < len(s); i++ {
		switch c := s[i]; c {
		case ',', '+':
			break loop
		case '"', ';', '<', '>':
			return a, 0, fmt.Errorf("%q in a subject must have a backslash before it", c)
		case '\\':
			if i+1 == len(s) {
				return a, 0, errors.New("the subject ends with a backslash")
			}
			if i+2 < len(s) {
				if b, err := hex.DecodeString(s[i+1 : i+3]); err == nil {
					v = append(v, b...)
					i += 2
					keep = len(v)
					continue
				}
			}
			i++
			if strings.IndexByte(` "#+,;<=>\`, s[i]) < 0 {
				return a, 0, fmt.Errorf("a backslash in a subject cannot be before %q", s[i])
			}
			v = append(v, s[i])
			keep = len(v)
		default:
			v = append(v, c)
			if c != ' ' {
				keep = len(v)
			}
		}
	}
	v = v[:keep]
	if len(v) == 0 {
		return a, 0, errors.New("part of the subject is empty")
	}
	if isHex {
		b, err := hex.DecodeString(string(v[1:]))
		if err != nil || len(b) == 0 {
			return a, 0, fmt.Errorf("%q is not hexadecimal", v)
		}
		return attribute{value: "#" + hex.EncodeToString(b)}, i, nil
	}
	if !utf8.Valid(v) {
		return a, 0, errors.New("the subject is not UTF-8 text")
	}
	return attribute{value: string(v), text: true}, i, nil
}
