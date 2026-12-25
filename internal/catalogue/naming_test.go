package catalogue

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/model"
)

func TestNamingApply(t *testing.T) {
	ch := model.ChannelRef{Group: "g", Channel: "c"}
	at := time.Date(2026, 12, 31, 13, 4, 5, 6, time.UTC)
	for _, c := range []struct {
		n        Naming
		in, want string // if empty, it is refused
	}{
		{Naming{}, "a.log", "a.log"},
		{Naming{Pattern: `.*\.log`}, "a.log", "a.log"},
		{Naming{Pattern: `.*\.log`}, "a.log.exe", ""},
		{Naming{Pattern: `\.log`}, "a.log", ""},
		{Naming{Pattern: `a|b`}, "ab", ""},
		{Naming{Pattern: `a|b`}, "b", "b"},
		{Naming{Pattern: `(?i)A.*`}, "abc", "abc"},
		{Naming{Pattern: `^a$`}, "a", "a"},
		{Naming{Pattern: `a`, Template: "x{name}"}, "a", "xa"}, // it is about the name before the change
		{Naming{Template: "{date}_{time}_{publisher}_{seq}_{name}"}, "a.log", "2026-12-31_130405_p.1_42_a.log"},
		{Naming{Template: "{date}T{time}", TimeZone: "Australia/Sydney"}, "a", "2027-01-01T000405"},
		{Naming{Template: "{name}"}, "{date}", "{date}"}, // which could not be published, but must not be expanded
		{Naming{Template: "x{name}"}, strings.Repeat("a", 200), ""},
		{Naming{Template: "{name}{name}"}, strings.Repeat("a", 100), strings.Repeat("a", 200)},
	} {
		if err := c.n.check(); err != nil {
			t.Errorf("%+v: %v", c.n, err)
		}
		if c.in == "{date}" {
			if got := c.n.fill(Supplied{Name: c.in, At: at}, time.UTC); got != c.want {
				t.Errorf("%+v made %q of %q", c.n, got, c.in)
			}
			continue
		}
		got, err := c.n.Apply(ch, Supplied{Name: c.in, Publisher: "p.1", At: at, Number: 42})
		if got != c.want || errors.Is(err, model.ErrName) != (c.want == "") || err != nil && !strings.Contains(err.Error(), "g/c") {
			t.Errorf("%+v made %q, %v of %q; want %q", c.n, got, err, c.in, c.want)
		}
	}
}

func TestNamingCheck(t *testing.T) {
	for _, c := range []struct {
		n     Naming
		field string
	}{
		{Naming{Pattern: "("}, "naming.pattern"},
		{Naming{Pattern: ")|("}, "naming.pattern"}, // it must be good by itself
		{Naming{Pattern: `(?=x)`}, "naming.pattern"},
		{Naming{Pattern: strings.Repeat("x", 501)}, "naming.pattern"},
		{Naming{Template: "{nmae}"}, "naming.template"},
		{Naming{Template: "{name"}, "naming.template"},
		{Naming{Template: "a b"}, "naming.template"},
		{Naming{Template: "../{name}"}, "naming.template"},
		{Naming{Template: "-{name}"}, "naming.template"},
		{Naming{Template: "logs/{name}"}, "naming.template"},
		{Naming{Template: strings.Repeat("x", 201)}, "naming.template"},
		{Naming{TimeZone: "Mars/Olympus"}, "naming.time_zone"},
		{Naming{TimeZone: "Local"}, "naming.time_zone"},
		{Naming{TimeZone: "../../etc/passwd"}, "naming.time_zone"},
	} {
		var f *model.FieldError
		if err := c.n.check(); !errors.Is(err, model.ErrInvalid) || !errors.As(err, &f) || f.Field != c.field {
			t.Errorf("%+v: %v", c.n, err)
		} else if strings.Contains(c.n.Template, "{nmae") && !strings.Contains(err.Error(), "{name}, {publisher}") {
			t.Errorf("it does not say what there is: %v", err)
		}
	}
}

func TestChangeOfChannel(t *testing.T) {
	n := int64(5)
	for want, c := range map[string]Channel{
		`Changed by x: name pattern was empty.`:          {Naming: Naming{Pattern: "a"}},
		`Changed by x: name template was empty.`:         {Naming: Naming{Template: "a"}},
		`Changed by x: unique names was "false".`:        {Naming: Naming{Unique: true}},
		`Changed by x: time zone of names was "UTC".`:    {Naming: Naming{TimeZone: "Asia/Tokyo"}},
		`Changed by x: open to subscribers was "false".`: {Open: true},
		`Changed by x: largest file in bytes was empty.`: {MaxFile: &n},
	} {
		if x := c.Change(Channel{}, Created{By: "x"}); x == nil || x.Note.Text != want {
			t.Errorf("%+v, want %q", x, want)
		}
	}
	if x := (Channel{Naming: Naming{TimeZone: "UTC"}}).Change(Channel{}, Created{By: "x"}); x != nil {
		t.Errorf("nothing changed, but %+v", x)
	}
}
