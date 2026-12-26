package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
)

func TestExampleMatchesDefaults(t *testing.T) {
	for what, text := range map[string]string{"example": Example, "empty": "", "comment": "# nothing\n"} {
		c, err := Read(strings.NewReader(text))
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if c.TrustedNetworks, c.ClientCAs = nil, nil; !reflect.DeepEqual(c, Default()) {
			t.Errorf("%s: %+v, want %+v", what, c, Default())
		}
	}
	if got := Default().Settings(); !reflect.DeepEqual(got, core.DefaultSettings) {
		t.Errorf("settings are %+v, want those of the specification", got)
	}
}

func TestSettings(t *testing.T) {
	c, err := Read(strings.NewReader("max_file_bytes: 5\nstaging_days: 2\nstaging_quota_bytes: 0\nupload_shortcut: off\nfree_space_floor_percent: 2.5\nreview_months: 3\nrecord_days: 30\nintegrity_scan_days: 2\nclock_jump_hours: 5\nclock_wait_hours: 0\ntrusted_networks: [10.0.0.0/8, 'fd00::/8']\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := c.Settings()
	if s.MaxFile != 5 || s.StagingLife != 48*time.Hour || s.StagingQuota == nil || *s.StagingQuota != 0 || s.Shortcut != catalogue.ShortcutOff || s.MinFree != 0.025 || s.ReviewMonths != 3 || s.RecordLife != 720*time.Hour || s.ClockJump != 5*time.Hour || s.ClockWait != 0 || c.IntegrityScan() != 48*time.Hour {
		t.Errorf("settings are %+v", s)
	}
	if n := c.Trusted(); len(n) != 2 || n[0].String() != "10.0.0.0/8" {
		t.Errorf("trusted networks are %v", n)
	}
}

func TestAddress(t *testing.T) {
	for given, want := range map[string]string{"": "", "https://panama.example": "https://panama.example", "http://10.1.2.3:8480/": "http://10.1.2.3:8480"} {
		c, err := Read(strings.NewReader("transfer: {address: '" + given + "'}\n"))
		if err != nil || c.Transfer.Address != want || c.Transfer.Listen != Default().Transfer.Listen {
			t.Errorf("%q: %+v, %v", given, c.Transfer, err)
		}
	}
	for _, given := range []string{"panama.example", "panama.example:8480", "ftp://panama.example", "https://", "https://panama.example/files", "https://me:it@panama.example", "https://panama.example?a", "https://panama.example#a"} {
		if _, err := Read(strings.NewReader("transfer: {address: '" + given + "'}\n")); err == nil || !strings.Contains(err.Error(), "is not an address such as") {
			t.Errorf("%q: %v", given, err)
		}
	}
}

func TestMap(t *testing.T) {
	c, err := Read(strings.NewReader("staging_days: 2\nmanagement: {listen: 'x:1', certificate: a, key: b, client_certificates: optional}\nclient_cas: [{name: n, certificate: c}]\n"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := c.Map()
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(m)
	for _, want := range []string{`"staging_days":2,`, `"review_months":12,`, `"max_file_bytes":null,`, `"listen":"x:1",`, `"key":"b",`, `"client_cas":[{"certificate":"c","name":"n","revocation_list":""}]`} {
		if err != nil || !strings.Contains(string(b), want) {
			t.Errorf("no %s in %s, %v", want, b, err)
		}
	}
	if _, ok := m["management"].(map[string]any)["port"]; ok || len(m) != reflect.TypeOf(c).NumField()-1 {
		t.Errorf("the keys are not those of the file: %s", b)
	}
}

func TestRefused(t *testing.T) {
	for text, want := range map[string]string{
		"staging_days: 3\n---\nstaging_days: 4":                        "one YAML document",
		"review_months: -1":                                            "review_months",
		"record_days: 0":                                               "record_days",
		"clock_jump_hours: -1":                                         "clock_jump_hours",
		"clock_wait_hours: -1":                                         "clock_wait_hours",
		"integrity_scan_days: -1":                                      "integrity_scan_days",
		"metrics: {listen: 8482}":                                      "metrics",
		"stagingdays: 3":                                               "stagingdays",
		"staging_days: 3\nstaging_days: 4":                             "already",
		"staging_days: 200000":                                         "staging_days",
		"staging_days: 0":                                              "staging_days",
		"max_file_bytes: 0":                                            "max_file_bytes",
		"max_file_bytes: 5GB":                                          "5GB",
		"staging_quota_bytes: -1":                                      "staging_quota_bytes",
		"free_space_floor_percent: 101":                                "free_space",
		"free_space_floor_percent: .nan":                               "free_space",
		"upload_shortcut: all":                                         "upload_shortcut",
		"trusted_networks: [10.0.0.1/8]":                               "did you mean 10.0.0.0/8",
		"trusted_networks: [10.0.0.1]":                                 "not a network",
		"transfer: {certificate: x}":                                   "together",
		"management: {key: x}":                                         "together",
		"transfer: {client_certificates: optional}":                    "HTTPS",
		"transfer: {certificate: x, key: y, client_certificates: yes}": "off, optional or required",
		"management: {listen: ':1', certificate: x, key: y, plain_http: true}":                                   "plain_http",
		"client_cas: [{name: a, certificate: x}]":                                                                "no effect",
		"transfer: {certificate: x, key: y}\nclient_cas: [{name: a b, certificate: x}]":                          "a b",
		"transfer: {certificate: x, key: y}\nclient_cas: [{name: a}]":                                            "no certificate",
		"transfer: {certificate: x, key: y}\nclient_cas: [{name: a, certificate: x}, {name: a, certificate: y}]": "two",
		"transfer: {certificate: x, key: y, client_certificates: off}\nclient_cas: [{name: a, certificate: x}]":  "no effect",
		"transfer: {listen: 8480}":              "listen",
		"management: {listen: ':8481'}":         "plain_http",
		"management: {listen: '10.1.1.1:8481'}": "plain_http",
	} {
		if _, err := Read(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want something about %q", text, err, want)
		}
	}
	for _, text := range []string{"management: {listen: ':1', certificate: x, key: y}", "metrics: {listen: ''}", "management: {listen: '10.1.1.1:8481', plain_http: true}", "management: {listen: 'localhost:1'}", "management: {listen: '[::1]:1'}"} {
		if _, err := Read(strings.NewReader(text)); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestCertificates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "panama.yaml")
	text := `
transfer: {certificate: s.crt, key: /etc/s.key}
management: {certificate: m.crt, key: m.key}
client_cas:
  - {name: a, certificate: sub/a.crt}
  - {name: b, certificate: b.crt, revocation_list: b.crl}
`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Transfer.Certificate != filepath.Join(dir, "s.crt") || c.Transfer.Key != "/etc/s.key" ||
		c.ClientCAs[0] != (CA{"a", filepath.Join(dir, "sub/a.crt"), ""}) || c.ClientCAs[1].RevocationList != filepath.Join(dir, "b.crl") {
		t.Errorf("files are %+v", c)
	}
	if c.Transfer.Certificates() != api.OptionalCertificates || c.Management.Certificates() != api.NoCertificates {
		t.Errorf("client certificates: %v and %v", c.Transfer.Certificates(), c.Management.Certificates())
	}
}
