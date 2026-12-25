// Package client uses the management API.
package client

import (
	"bytes"
	"cmp"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

// Client makes requests as one account.
type Client struct {
	url    string // such as http://127.0.0.1:8481
	user   string // {group}/{account}, or empty if a certificate says who we are
	secret string
	http   *http.Client
}

// Error is a refusal by the server.
type Error struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// NotFound reports whether err says that something does not exist.
func NotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// CurlConfig is the text of a curl configuration file that says who to be.
func CurlConfig(user, secret string) string { return fmt.Sprintf("user = \"%s:%s\"\n", user, secret) }

// New makes a client for the management port at a URL. It takes who to be, and
// which CA to trust, from a curl configuration file, as client/panama.sh does.
// That is the options user, cert, key and cacert. It ignores all others.
func New(url, path string) (*Client, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	options, err := parseCurlConfig(string(b))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	c := &Client{url: strings.TrimSuffix(url, "/")}
	conf := &tls.Config{}
	if user := options["user"]; user != "" {
		var ok bool
		if c.user, c.secret, ok = strings.Cut(user, ":"); !ok {
			return nil, fmt.Errorf("%s: user must be in the form group/account:secret", path)
		}
	} else if cert := options["cert"]; cert != "" {
		pair, err := tls.LoadX509KeyPair(cert, cmp.Or(options["key"], cert))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		conf.Certificates = []tls.Certificate{pair}
	} else {
		return nil, fmt.Errorf(`%s does not say who you are; it needs a line like: user = "group/account:secret"`, path)
	}
	if ca := options["cacert"]; ca != "" {
		b, err := os.ReadFile(ca)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		conf.RootCAs = x509.NewCertPool()
		if !conf.RootCAs.AppendCertsFromPEM(b) {
			return nil, fmt.Errorf("%s: %s has no certificate", path, ca)
		}
	}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.TLSClientConfig = conf
	t.ResponseHeaderTimeout = 10 * time.Minute // a server checks and stores a large file before it answers
	c.http = &http.Client{Transport: t}
	return c, nil
}

var curlLine = regexp.MustCompile(`^\s*(?:--?)?([A-Za-z][A-Za-z0-9.-]*)(?:\s*[=:]\s*|\s+|$)(.*)$`)

// parseCurlConfig reads a curl configuration file. The last of several lines for
// the same option is the one that counts, as it is for curl.
func parseCurlConfig(text string) (map[string]string, error) {
	short := map[string]string{"u": "user", "E": "cert"}
	out := map[string]string{}
	for n, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || line[0] == '#' {
			continue
		}
		m := curlLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("line %d makes no sense", n+1)
		}
		name, value := m[1], m[2]
		if !strings.HasPrefix(value, `"`) {
			value, _, _ = strings.Cut(value, " ")
		} else {
			var b strings.Builder
			closed := false
			for i := 1; i < len(value) && !closed; i++ {
				switch c := value[i]; {
				case c == '"':
					closed = true
				case c == '\\' && i+1 < len(value):
					i++
					b.WriteByte(value[i])
				default:
					b.WriteByte(c)
				}
			}
			if !closed {
				return nil, fmt.Errorf("line %d has no closing quote", n+1)
			}
			value = b.String()
		}
		if long, ok := short[name]; ok {
			name = long
		}
		out[name] = value
	}
	return out, nil
}

// Do sends in as JSON, unless it is nil, and decodes the reply into out. A
// PATCH needs the ETag of what it changes. Do returns the ETag of the reply.
func (c *Client) Do(ctx context.Context, method, path, etag string, in, out any) (string, error) {
	var body io.Reader
	size := int64(0)
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		body, size = bytes.NewReader(b), int64(len(b))
	}
	h := http.Header{}
	if method == http.MethodPatch {
		h.Set("Content-Type", "application/merge-patch+json")
		h.Set("If-Match", etag)
	} else if in != nil {
		h.Set("Content-Type", "application/json")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	resp, err := c.Send(ctx, method, path, h, body, size)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if out != nil {
		d := json.NewDecoder(resp.Body)
		d.UseNumber()
		if err := d.Decode(out); err != nil {
			return "", fmt.Errorf("the reply from %s makes no sense: %w", c.url, err)
		}
	}
	return resp.Header.Get("ETag"), nil
}

// Send sends anything, and returns the reply, whose body the caller must close.
// If the server refuses, it returns an *Error instead. There is no limit on how
// long a transfer may take.
func (c *Client) Send(ctx context.Context, method, path string, h http.Header, body io.Reader, size int64) (*http.Response, error) {
	r, err := http.NewRequestWithContext(ctx, method, c.url+path, body)
	if err != nil {
		return nil, err
	}
	for k, v := range h {
		r.Header[k] = v
	}
	if body != nil {
		r.ContentLength = size
	}
	if c.user != "" {
		r.SetBasicAuth(c.user, c.secret)
	}
	r.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(r)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	e := &Error{Status: resp.StatusCode}
	if json.NewDecoder(resp.Body).Decode(e) != nil || e.Message == "" {
		e.Message = fmt.Sprintf("%s answered %s; is it the management port of a Panama server?", c.url, resp.Status)
	}
	return nil, e
}

// List returns every item of a list, however many pages it takes.
func (c *Client) List(ctx context.Context, path string) (all []map[string]any, err error) {
	after := ""
	for {
		var page struct {
			Items []map[string]any `json:"items"`
			Next  *string          `json:"next"`
		}
		// Names never need encoding.
		if _, err := c.Do(ctx, "GET", path+"?limit=1000&after="+after, "", nil, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Items...)
		if page.Next == nil {
			return all, nil
		}
		after = *page.Next
	}
}
