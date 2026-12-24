package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"
)

// This file checks every reply that a test receives against api/openapi.yaml,
// so that the description cannot quietly become fiction.

type schema struct {
	Ref        string             `yaml:"$ref"`
	Type       any                `yaml:"type"`
	Required   []string           `yaml:"required"`
	Properties map[string]*schema `yaml:"properties"`
	Items      *schema            `yaml:"items"`
	Enum       []any              `yaml:"enum"`
	Stage      int                `yaml:"x-panama-stage"`
}

type describedResponse struct {
	Ref     string `yaml:"$ref"`
	Content map[string]struct {
		Schema *schema `yaml:"schema"`
	} `yaml:"content"`
}

type description struct {
	Paths      map[string]map[string]yaml.Node `yaml:"paths"`
	Components struct {
		Schemas   map[string]*schema           `yaml:"schemas"`
		Responses map[string]describedResponse `yaml:"responses"`
	} `yaml:"components"`
}

var openAPI = sync.OnceValue(func() (d description) {
	b, err := os.ReadFile("../../api/openapi.yaml")
	if err == nil {
		err = yaml.Unmarshal(b, &d)
	}
	if err != nil {
		panic(err)
	}
	return d
})

// segment says how well part of a path fits a template: 2 if it is the same, 1
// if the template has a parameter there, and 0 if it does not fit.
func segment(template, part string) int {
	switch {
	case template == part:
		return 2
	case strings.HasPrefix(template, "{") && part != "" && part != "~" && part != "-":
		return 1
	}
	return 0
}

// checkReply returns what is wrong with a reply according to the description.
func checkReply(method, path string, resp *http.Response, body string) error {
	d := openAPI()
	parts := strings.Split(path, "/")
	best, found := -1, ""
	for template := range d.Paths {
		ts, score := strings.Split(template, "/"), 0
		if len(ts) != len(parts) {
			continue
		}
		for i, t := range ts {
			n := segment(t, parts[i])
			if n == 0 {
				score = -1
				break
			}
			score += n
		}
		if score > best {
			best, found = score, template
		}
	}
	if found == "" {
		if resp.StatusCode == http.StatusNotFound {
			return nil
		}
		return fmt.Errorf("the path is not described, and the status is %d", resp.StatusCode)
	}
	node, ok := d.Paths[found][strings.ToLower(method)]
	if !ok {
		if resp.StatusCode == http.StatusMethodNotAllowed {
			return nil
		}
		return fmt.Errorf("%s is not described, and the status is %d", found, resp.StatusCode)
	}
	var op struct {
		Responses map[string]describedResponse `yaml:"responses"`
	}
	if err := node.Decode(&op); err != nil {
		return err
	}
	if resp.StatusCode == http.StatusInternalServerError {
		return nil // described for all of them at once
	}
	r, ok := op.Responses[fmt.Sprint(resp.StatusCode)]
	if !ok {
		return fmt.Errorf("status %d is not described for %s", resp.StatusCode, found)
	}
	if r.Ref != "" {
		r = d.Components.Responses[r.Ref[strings.LastIndex(r.Ref, "/")+1:]]
	}
	if body == "" || resp.Header.Get("Content-Type") != "application/json" {
		return nil
	}
	c, ok := r.Content["application/json"]
	if !ok || c.Schema == nil {
		return fmt.Errorf("a JSON reply with status %d is not described for %s", resp.StatusCode, found)
	}
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return err
	}
	return checkValue("the reply", v, c.Schema)
}

func checkValue(where string, v any, s *schema) error {
	if s.Ref != "" {
		s = openAPI().Components.Schemas[s.Ref[strings.LastIndex(s.Ref, "/")+1:]]
	}
	if s.Type != nil && !strings.Contains(fmt.Sprint(s.Type), typeOf(v)) && !(typeOf(v) == "integer" && strings.Contains(fmt.Sprint(s.Type), "number")) {
		return fmt.Errorf("%s is %v, which should be of type %v", where, v, s.Type)
	}
	if len(s.Enum) > 0 && !strings.Contains(fmt.Sprintln(s.Enum), fmt.Sprint(v)) {
		return fmt.Errorf("%s is %v, which is not one of %v", where, v, s.Enum)
	}
	switch v := v.(type) {
	case []any:
		for i, x := range v {
			if s.Items == nil {
				break
			}
			if err := checkValue(fmt.Sprintf("%s[%d]", where, i), x, s.Items); err != nil {
				return err
			}
		}
	case map[string]any:
		if s.Properties == nil {
			break
		}
		for _, r := range s.Required {
			if _, ok := v[r]; !ok {
				return fmt.Errorf("%s has no %q", where, r)
			}
		}
		for k, x := range v {
			p, ok := s.Properties[k]
			if !ok {
				return fmt.Errorf("%s has %q, which is not described", where, k)
			}
			if p.Stage > 1 {
				return fmt.Errorf("%s has %q, which is described as belonging to stage %d", where, k, p.Stage)
			}
			if err := checkValue(where+"."+k, x, p); err != nil {
				return err
			}
		}
	}
	return nil
}

func typeOf(v any) string {
	switch v := v.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case float64:
		if v == float64(int64(v)) {
			return "integer"
		}
		return "number"
	case []any:
		return "array"
	}
	return "object"
}
