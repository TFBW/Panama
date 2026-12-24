// Package client uses the management API.
package client

import (
	"bytes"
	"context"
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
	URL    string // such as http://127.0.0.1:8481
	User   string // {group}/{account}
	Secret string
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

var userLine = regexp.MustCompile(`(?m)^\s*user\s*[=:\s]\s*"([^":]+):([^"]+)"\s*$`)

// CurlConfig is the text of a curl configuration file that says who to be.
func CurlConfig(user, secret string) string { return fmt.Sprintf("user = \"%s:%s\"\n", user, secret) }

// ReadIdentity takes the account and secret from a curl configuration file, as
// used by client/panama.sh. It ignores everything else in the file.
func ReadIdentity(path string) (user, secret string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", err
	}
	m := userLine.FindSubmatch(b)
	if m == nil {
		return "", "", fmt.Errorf(`%s has no line like: user = "group/account:secret"`, path)
	}
	return string(m[1]), string(m[2]), nil
}

var httpClient = &http.Client{Timeout: time.Minute}

// Do sends in as JSON, unless it is nil, and decodes the reply into out. A
// PATCH needs the ETag of what it changes. Do returns the ETag of the reply.
func (c *Client) Do(ctx context.Context, method, path, etag string, in, out any) (string, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return "", err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.URL, "/")+path, body)
	if err != nil {
		return "", err
	}
	r.SetBasicAuth(c.User, c.Secret)
	r.Header.Set("Accept", "application/json")
	if method == http.MethodPatch {
		r.Header.Set("Content-Type", "application/merge-patch+json")
		r.Header.Set("If-Match", etag)
	} else if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := httpClient.Do(r)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	d := json.NewDecoder(resp.Body)
	d.UseNumber()
	if resp.StatusCode/100 != 2 {
		e := &Error{Status: resp.StatusCode}
		if d.Decode(e) != nil || e.Message == "" {
			e.Message = fmt.Sprintf("%s answered %s; is it the management port of a Panama server?", c.URL, resp.Status)
		}
		return "", e
	}
	if out != nil {
		if err := d.Decode(out); err != nil {
			return "", fmt.Errorf("the reply from %s makes no sense: %w", c.URL, err)
		}
	}
	return resp.Header.Get("ETag"), nil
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
