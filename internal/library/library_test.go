package library

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/TFBW/Panama"
	"github.com/TFBW/Panama/internal/config"
)

const root = "../.."

func get(t *testing.T, h http.Handler, method, path string, headers ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	for i := 0; i < len(headers); i += 2 {
		r.Header.Set(headers[i], headers[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func handler(t *testing.T) http.Handler {
	t.Helper()
	h, err := Handler()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestFiles(t *testing.T) {
	h := handler(t)
	for path, from := range map[string]string{
		"/help/index.md": "docs/guide/index.md", "/help/moving.md": "docs/guide/moving.md", "/files/panama.sh": "client/panama.sh",
		"/files/openapi.yaml": "api/openapi.yaml", "/files/render-farm.yaml": "examples/render-farm.yaml", "/files/private-ca.sh": "examples/private-ca.sh",
	} {
		want, err := os.ReadFile(filepath.Join(root, from))
		if err != nil {
			t.Fatal(err)
		}
		w := get(t, h, "GET", path)
		if w.Code != 200 || w.Body.String() != string(want) {
			t.Errorf("%s: %d, and %d bytes instead of %d", path, w.Code, w.Body.Len(), len(want))
		}
		for name, value := range map[string]string{"X-Content-Type-Options": "nosniff", "Cache-Control": "no-cache", "Content-Security-Policy": "default-src 'none'"} {
			if w.Header().Get(name) != value {
				t.Errorf("%s: %s is %q", path, name, w.Header().Get(name))
			}
		}
		if kind := w.Header().Get("Content-Type"); strings.Contains(kind, "html") {
			t.Errorf("%s is sent as %s", path, kind)
		}
		if again := get(t, h, "GET", path, "If-None-Match", w.Header().Get("ETag")); again.Code != 304 {
			t.Errorf("%s: %d for what is there already", path, again.Code)
		}
	}
	if w := get(t, h, "HEAD", "/files/panama.sh"); w.Code != 200 || w.Body.Len() != 0 {
		t.Errorf("HEAD: %d, %d bytes", w.Code, w.Body.Len())
	}
	for _, path := range []string{"/help/", "/help/nothing.md", "/files/", "/files/../panama.go", "/files/panama.go", "/help/panama.sh"} {
		if w := get(t, h, "GET", path); w.Code != 404 || !strings.Contains(w.Body.String(), "/help/index.md") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	if w := get(t, h, "POST", "/help/index.md"); w.Code != 405 || w.Header().Get("Allow") != "GET, HEAD" {
		t.Errorf("POST: %d", w.Code)
	}
}

// TestDescription checks that the description of the API is the same in both forms,
// and in the same order.
func TestDescription(t *testing.T) {
	text := get(t, handler(t), "GET", "/files/openapi.json").Body.Bytes()
	var fromJSON, fromYAML any
	if err := json.Unmarshal(text, &fromJSON); err != nil {
		t.Fatal(err)
	}
	original, _ := panama.Files.ReadFile("api/openapi.yaml")
	if err := yaml.Unmarshal(original, &fromYAML); err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(fromJSON)
	b, err := json.Marshal(fromYAML)
	if err != nil || string(a) != string(b) {
		t.Errorf("they differ (%v)", err)
	}
	if i, j := strings.Index(string(text), `"/v1/~/staging":`), strings.Index(string(text), `"/v1/-/util/address":`); i < 0 || j < i {
		t.Errorf("not in the same order: %d, %d", i, j)
	}
}

var (
	fence   = regexp.MustCompile("(?ms)^```(.*?)\n(.*?)^```$")
	link    = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	heading = regexp.MustCompile(`(?m)^#+ (.*)$`)
	odd     = regexp.MustCompile(`[^\w\- ]`)
	id      = regexp.MustCompile(`(?m)^      operationId: (\w+)$`)
)

func slugs(text string) []string {
	var out []string
	for _, m := range heading.FindAllStringSubmatch(fence.ReplaceAllString(text, ""), -1) {
		out = append(out, strings.ReplaceAll(odd.ReplaceAllString(strings.ToLower(m[1]), ""), " ", "-"))
	}
	return out
}

// TestLinks follows every link from one document to another.
func TestLinks(t *testing.T) {
	var pages []string
	for _, p := range []string{"README.md", "docs/*.md", "docs/guide/*.md"} {
		found, _ := filepath.Glob(filepath.Join(root, p))
		pages = append(pages, found...)
	}
	if len(pages) < 15 {
		t.Fatalf("only %v", pages)
	}
	count := 0
	for _, page := range pages {
		text, _ := os.ReadFile(page)
		inGuide := strings.Contains(page, "guide")
		for _, m := range link.FindAllStringSubmatch(fence.ReplaceAllString(string(text), ""), -1) {
			if strings.HasPrefix(m[1], "https://") {
				continue
			}
			count++
			file, part, _ := strings.Cut(m[1], "#")
			to := page
			if file != "" {
				to = filepath.Join(filepath.Dir(page), file)
			}
			target, err := os.ReadFile(to)
			if err != nil {
				if info, err := os.Stat(to); err != nil || !info.IsDir() || inGuide {
					t.Errorf("%s: %s is not there", page, m[1])
				}
				continue
			}
			if rel, _ := filepath.Rel(root, to); inGuide {
				if _, err := fs.Stat(panama.Files, rel); err != nil {
					t.Errorf("%s: %s is not in the program", page, m[1])
				}
			}
			if part == "" {
				continue
			}
			parts := slugs(string(target))
			if strings.HasSuffix(to, ".yaml") {
				parts = nil
				for _, m := range id.FindAllStringSubmatch(string(target), -1) {
					parts = append(parts, m[1])
				}
			}
			if !slices.Contains(parts, part) {
				t.Errorf("%s: %s has no such part", page, m[1])
			}
		}
	}
	if count < 50 {
		t.Errorf("only %d links", count)
	}
}

// TestGuide checks that the browser lists every page, and that every settings file
// that the guide shows is one.
func TestGuide(t *testing.T) {
	script, err := os.ReadFile(filepath.Join(root, "internal/ui/assets/help.js"))
	if err != nil {
		t.Fatal(err)
	}
	pages, _ := fs.Glob(panama.Files, "docs/guide/*.md")
	settings := 0
	for _, page := range pages {
		name := strings.TrimSuffix(filepath.Base(page), ".md")
		if name != "index" && !strings.Contains(string(script), `["`+name+`", "`) {
			t.Errorf("the browser does not list %s", name)
		}
		text, _ := panama.Files.ReadFile(page)
		all := ""
		for _, m := range fence.FindAllStringSubmatch(string(text), -1) {
			if m[1] != "yaml" || strings.HasPrefix(m[2], "groups:") {
				continue
			}
			settings++
			all += m[2]
		}
		// Together, because the later ones build on those before.
		if _, err := config.Read(strings.NewReader(all)); err != nil {
			t.Errorf("%s: these settings are refused: %v\n%s", page, err, all)
		}
	}
	if len(pages) != 13 || settings < 3 {
		t.Errorf("%d pages, %d settings", len(pages), settings)
	}
}
