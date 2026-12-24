package config

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
)

func TestExampleMatchesDefaults(t *testing.T) {
	for what, text := range map[string]string{"example": Example, "empty": "", "comment": "# nothing\n"} {
		c, err := Read(strings.NewReader(text))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if c.TrustedNetworks = nil; !reflect.DeepEqual(c, Default()) {
			t.Errorf("%s: %+v, want %+v", what, c, Default())
		}
	}
	if got := Default().Settings(); !reflect.DeepEqual(got, core.DefaultSettings) {
		t.Errorf("settings are %+v, want those of the specification", got)
	}
}

func TestSettings(t *testing.T) {
	c, err := Read(strings.NewReader("max_file_bytes: 5\nstaging_days: 2\nstaging_quota_bytes: 0\nupload_shortcut: off\nfree_space_floor_percent: 2.5\ntrusted_networks: [10.0.0.0/8, 'fd00::/8']\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Settings()
	if s.MaxFile != 5 || s.StagingLife != 48*time.Hour || s.StagingQuota == nil || *s.StagingQuota != 0 || s.Shortcut != catalogue.ShortcutOff || s.MinFree != 0.025 {
		t.Errorf("settings are %+v", s)
	}
	if n := c.Trusted(); len(n) != 2 || n[0].String() != "10.0.0.0/8" {
		t.Errorf("trusted networks are %v", n)
	}
}

func TestRefused(t *testing.T) {
	for text, want := range map[string]string{
		"staging_days: 3\n---\nstaging_days: 4": "one YAML document",
		"stagingdays: 3":                        "stagingdays",
		"staging_days: 3\nstaging_days: 4":      "already",
		"staging_days: 200000":                  "staging_days",
		"staging_days: 0":                       "staging_days",
		"max_file_bytes: 0":                     "max_file_bytes",
		"max_file_bytes: 5GB":                   "5GB",
		"staging_quota_bytes: -1":               "staging_quota_bytes",
		"free_space_floor_percent: 101":         "free_space",
		"free_space_floor_percent: .nan":        "free_space",
		"upload_shortcut: all":                  "upload_shortcut",
		"trusted_networks: [10.0.0.1/8]":        "did you mean 10.0.0.0/8",
		"trusted_networks: [10.0.0.1]":          "not a network",
		"transfer: {listen: 8480}":              "listen",
		"management: {listen: ':8481'}":         "plain_http",
		"management: {listen: '10.1.1.1:8481'}": "plain_http",
	} {
		if _, err := Read(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want something about %q", text, err, want)
		}
	}
	for _, text := range []string{"management: {listen: '10.1.1.1:8481', plain_http: true}", "management: {listen: 'localhost:1'}", "management: {listen: '[::1]:1'}"} {
		if _, err := Read(strings.NewReader(text)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}
