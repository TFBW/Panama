package ui

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func get(h http.Handler, method, path string, headers ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://panama/", nil)
	r.URL.Path = path // as it is, however odd
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestHandler(t *testing.T) {
	h, err := Handler("")
	if err != nil {
		t.Fatal(err)
	}
	for path, kind := range map[string]string{"/": "text/html; charset=utf-8", "/index.html": "text/html; charset=utf-8", "/app.js": "text/javascript; charset=utf-8", "/hash.js": "text/javascript; charset=utf-8", "/style.css": "text/css; charset=utf-8", "/icon.svg": "image/svg+xml"} {
		w := get(h, "GET", path)
		if w.Code != 200 || w.Header().Get("Content-Type") != kind || w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Body.Len() == 0 {
			t.Errorf("%s: %d %v", path, w.Code, w.Header())
		}
		p := w.Header().Get("Content-Security-Policy")
		for _, want := range []string{"default-src 'none'", "script-src 'self'", "worker-src 'self'", "frame-ancestors 'none'", "base-uri 'none'"} {
			if !strings.Contains(p, want) || strings.Contains(p, "unsafe") {
				t.Errorf("%s: the policy is %q", path, p)
			}
		}
		if w := get(h, "GET", path, "If-None-Match", w.Header().Get("ETag")); w.Code != 304 || w.Body.Len() != 0 {
			t.Errorf("%s again: %d, %d bytes", path, w.Code, w.Body.Len())
		}
		if w := get(h, "HEAD", path); w.Code != 200 || w.Body.Len() != 0 {
			t.Errorf("HEAD %s: %d, %d bytes", path, w.Code, w.Body.Len())
		}
	}
	for _, path := range []string{"/x.js", "/app", "/../ui.go", "/../ui_test.js", "//app.js", "/./app.js", "/assets/app.js", "/app.js/"} {
		if w := get(h, "GET", path); w.Code != 404 {
			t.Errorf("%s: %d", path, w.Code)
		}
	}
	if w := get(h, "POST", "/"); w.Code != 405 {
		t.Errorf("POST: %d", w.Code)
	}
}

func TestOtherFiles(t *testing.T) {
	dir := t.TempDir()
	if _, err := Handler(dir); err == nil {
		t.Error("a directory without an index.html was accepted")
	}
	for name, text := range map[string]string{"index.html": "mine", "secret.txt": "x", "sub/a.js": "1"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h, err := Handler(dir)
	if err != nil {
		t.Fatal(err)
	}
	if w := get(h, "GET", "/"); w.Body.String() != "mine" {
		t.Errorf("/ is %q", w.Body)
	}
	if w := get(h, "GET", "/sub/a.js"); w.Body.String() != "1" {
		t.Errorf("/sub/a.js is %q", w.Body)
	}
	if w := get(h, "GET", "/secret.txt"); w.Code != 404 {
		t.Errorf("a file of another kind: %d", w.Code)
	}
}

// The policy would stop these from working, which is easy to overlook, or they
// would be a way in for whatever somebody wrote in a record.
func TestAssets(t *testing.T) {
	bad := regexp.MustCompile(`innerHTML|outerHTML|insertAdjacentHTML|document\.write|\beval\(|new Function|https?://(www\.w3\.org)?|\son[a-z]+="|style="|localStorage|sessionStorage`)
	err := fs.WalkDir(assets, "assets", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, err := assets.ReadFile(path)
		for _, found := range bad.FindAllString(string(b), -1) {
			if found != "http://www.w3.org" {
				t.Errorf("%s has %q", path, found)
			}
		}
		return err
	})
	if err != nil {
		t.Error(err)
	}
}
