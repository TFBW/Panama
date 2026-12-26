// Package library serves the guide, and the files that go with it: the shell
// client, the examples, and the description of the API. They are the same on every
// server of the same version, and say nothing about this one, so anybody may
// have them. Somebody who cannot sign in may need them the most.
package library

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/TFBW/Panama"
)

type file struct {
	kind, tag string
	content   []byte
}

// Handler serves /help/{topic}.md, and /files/{name}.
func Handler() (http.Handler, error) {
	files := map[string]file{}
	add := func(at, kind string, content []byte) {
		files[at] = file{kind, fmt.Sprintf(`"%x"`, sha256.Sum256(content)), content}
	}
	err := fs.WalkDir(panama.Files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := panama.Files.ReadFile(name)
		if err != nil {
			return err
		}
		if strings.HasPrefix(name, "docs/guide/") {
			add("/help/"+path.Base(name), "text/markdown; charset=utf-8", content)
			return nil
		}
		add("/files/"+path.Base(name), "text/plain; charset=utf-8", content)
		if path.Base(name) == "openapi.yaml" {
			if content, err = toJSON(content); err != nil {
				return fmt.Errorf("%s: %w", name, err)
			}
			add("/files/openapi.json", "application/json", content)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "this is only for reading", http.StatusMethodNotAllowed)
			return
		}
		f, ok := files[r.URL.Path]
		if !ok {
			http.Error(w, "no such file; /help/index.md says what there is", http.StatusNotFound)
			return
		}
		h.Set("Content-Type", f.kind)
		h.Set("Content-Security-Policy", "default-src 'none'")
		h.Set("Cache-Control", "no-cache") // which means to ask whether it changed
		h.Set("ETag", f.tag)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(f.content))
	}), nil
}

// toJSON turns YAML into JSON with everything in the same order, because the order
// was chosen for people to read.
func toJSON(text []byte) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(text, &doc); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	err := write(&out, &doc)
	return out.Bytes(), err
}

func write(out *bytes.Buffer, n *yaml.Node) error {
	switch n.Kind {
	case yaml.DocumentNode:
		return write(out, n.Content[0])
	case yaml.MappingNode:
		out.WriteByte('{')
		for i := 0; i < len(n.Content); i += 2 {
			if i > 0 {
				out.WriteByte(',')
			}
			key, err := json.Marshal(n.Content[i].Value)
			if err != nil {
				return err
			}
			out.Write(key)
			out.WriteByte(':')
			if err := write(out, n.Content[i+1]); err != nil {
				return err
			}
		}
		out.WriteByte('}')
	case yaml.SequenceNode:
		out.WriteByte('[')
		for i, x := range n.Content {
			if i > 0 {
				out.WriteByte(',')
			}
			if err := write(out, x); err != nil {
				return err
			}
		}
		out.WriteByte(']')
	case yaml.ScalarNode:
		var v any
		if err := n.Decode(&v); err != nil {
			return err
		}
		text, err := json.Marshal(v)
		if err != nil {
			return err
		}
		out.Write(text)
	default:
		return fmt.Errorf("line %d: aliases are not supported", n.Line)
	}
	return nil
}
