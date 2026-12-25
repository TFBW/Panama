package catalogue

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata" // for machines that have no list of time zones

	"github.com/TFBW/Panama/internal/model"
)

// MaxPattern and MaxTemplate are the longest that a naming policy can have.
const (
	MaxPattern  = 500
	MaxTemplate = 200
)

// Naming is a channel's policy on the names of the files published to it. The
// zero value accepts any name as it is.
type Naming struct {
	// Pattern is a regular expression that a name must match, all of it, before
	// Template changes it. Empty means any name.
	Pattern string `json:"pattern,omitempty"`

	// Template makes the final name. It can contain the placeholders. Empty
	// means the name as it was given.
	Template string `json:"template,omitempty"`

	// Unique refuses a final name that a message in the channel has already,
	// unless that was withdrawn.
	Unique bool `json:"unique,omitempty"`

	// TimeZone is for the date and time in Template. Empty means UTC.
	TimeZone string `json:"time_zone,omitempty"`
}

// Supplied is what goes into a name.
type Supplied struct {
	Name      string
	Publisher string
	At        time.Time
	Number    int64 // of the message in the channel, from 1
}

func (n Naming) zone() string { return cmp.Or(n.TimeZone, "UTC") }

func (n Naming) location() (*time.Location, error) {
	// The server's own zone is not a property of the channel, and would change
	// if the channel moved.
	if n.TimeZone == "Local" {
		return nil, fmt.Errorf("unknown time zone Local")
	}
	return time.LoadLocation(n.TimeZone)
}

func (n Naming) fill(s Supplied, zone *time.Location) string {
	at := s.At.In(zone)
	return strings.NewReplacer("{name}", s.Name, "{publisher}", s.Publisher, "{date}", at.Format(time.DateOnly), "{time}", at.Format("150405"),
		"{seq}", strconv.FormatInt(s.Number, 10)).Replace(n.Template)
}

func (n Naming) check() error {
	if len(n.Pattern) > MaxPattern {
		return model.InvalidField("naming.pattern", "pattern can have at most %d bytes", MaxPattern)
	} else if _, err := regexp.Compile(n.Pattern); err != nil {
		return model.InvalidField("naming.pattern", "pattern is not a regular expression in the form that RE2 uses: %v", err)
	}
	zone, err := n.location()
	if err != nil {
		return model.InvalidField("naming.time_zone", "time_zone %q is not one such as UTC or Australia/Sydney", n.TimeZone)
	}
	if n.Template == "" {
		return nil
	}
	const known = "{name}, {publisher}, {date}, {time} and {seq}"
	if len(n.Template) > MaxTemplate {
		return model.InvalidField("naming.template", "template can have at most %d bytes", MaxTemplate)
	}
	// Whatever is wrong with a harmless example is wrong with the template.
	example := n.fill(Supplied{Name: "x", Publisher: "x", At: time.Unix(0, 0), Number: 1}, zone)
	if strings.ContainsAny(example, "{}") {
		return model.InvalidField("naming.template", "in braces, template can have only %s", known)
	} else if err := model.CheckName(example); err != nil {
		return model.InvalidField("naming.template", "template would give names such as %q, which nothing can have", example)
	}
	return nil
}

// Apply returns the final name of a file, or model.ErrName if the policy refuses
// it. Whether another has the same name is for the caller to find out.
func (n Naming) Apply(ch model.ChannelRef, s Supplied) (string, error) {
	if n.Pattern != "" {
		// The pattern by itself is known to be good.
		if p, err := regexp.Compile(`\A(?:` + n.Pattern + `)\z`); err != nil {
			return "", err
		} else if !p.MatchString(s.Name) {
			return "", fmt.Errorf("%w: channel %s takes only names that match %s, and %s does not", model.ErrName, ch, n.Pattern, s.Name)
		}
	}
	if n.Template == "" {
		return s.Name, nil
	}
	zone, err := n.location()
	if err != nil {
		return "", err
	}
	name := n.fill(s, zone)
	if err := model.CheckName(name); err != nil { // it can only be too long
		return "", fmt.Errorf("%w: in channel %s, %s would become longer than %d characters", model.ErrName, ch, s.Name, model.MaxNameLength)
	}
	return name, nil
}

// Taken is the error for a name that a unique message has already.
func Taken(ch model.ChannelRef, name string) error {
	return fmt.Errorf("%w: channel %s has a file called %s already", model.ErrName, ch, name)
}

// Admits returns model.ErrTooLarge if a file is larger than the channel takes.
func (c Channel) Admits(length int64) error {
	if c.MaxFile != nil && length > *c.MaxFile {
		return fmt.Errorf("%w: channel %s takes at most %d bytes", model.ErrTooLarge, c.ChannelRef, *c.MaxFile)
	}
	return nil
}
