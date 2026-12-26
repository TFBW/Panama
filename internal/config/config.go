// Package config reads the server's configuration file.
package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/TFBW/Panama/internal/api"
	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
	"github.com/TFBW/Panama/internal/model"
)

// Config is what the file says. Default has the values of anything left out.
type Config struct {
	Transfer   Port `yaml:"transfer"`
	Management struct {
		Port      `yaml:",inline"`
		PlainHTTP bool   `yaml:"plain_http"`
		UI        string `yaml:"ui"`
	} `yaml:"management"`
	Metrics struct {
		Listen string `yaml:"listen"`
	} `yaml:"metrics"`
	ClientCAs       []CA     `yaml:"client_cas"`
	TrustedNetworks []string `yaml:"trusted_networks"`
	StatedNetworks  []string `yaml:"stated_identity_networks"`
	MaxFileBytes    *int64   `yaml:"max_file_bytes"`
	StagingDays     int      `yaml:"staging_days"`
	StagingQuota    *int64   `yaml:"staging_quota_bytes"`
	UploadShortcut  string   `yaml:"upload_shortcut"`
	ReviewMonths    int      `yaml:"review_months"`
	RecordDays      int      `yaml:"record_days"`
	ScanDays        int      `yaml:"integrity_scan_days"`
	ClockJump       int      `yaml:"clock_jump_hours"`
	ClockWait       int      `yaml:"clock_wait_hours"`
	FreeSpaceFloor  float64  `yaml:"free_space_floor_percent"`

	trusted, believed []netip.Prefix
}

// Port is how to serve one port. With a certificate, that is by HTTPS.
type Port struct {
	Listen             string `yaml:"listen"`
	Certificate        string `yaml:"certificate"`         // file
	Key                string `yaml:"key"`                 // file
	ClientCertificates string `yaml:"client_certificates"` // if empty, the default for the port
}

// CA is one whose certificates may identify clients.
type CA struct {
	Name           string `yaml:"name"`
	Certificate    string `yaml:"certificate"`     // file
	RevocationList string `yaml:"revocation_list"` // file, or empty
}

// Certificates says whether the port accepts them from clients.
func (p Port) Certificates() api.Certificates { return clientCertificates[p.ClientCertificates] }

var clientCertificates = map[string]api.Certificates{
	"off": api.NoCertificates, "optional": api.OptionalCertificates, "required": api.OnlyCertificates,
}

// Example is a file that says the same as Default, with explanations.
const Example = `# Panama server configuration. Restart the server after changing it.
# Everything is optional; these are the defaults.

# Where producers and consumers connect.
#
# With a certificate and its key, the port uses HTTPS. These are files, in PEM
# form. The certificate's file should also have any intermediate certificates,
# after it. When the files are replaced, the server notices within seconds.
#
# With HTTPS, clients can use certificates to prove who they are:
#   off        no
#   optional   yes, or a secret (the default)
#   required   yes, and nothing else
transfer:
  listen: 127.0.0.1:8480
  # certificate: /etc/panama/server.crt
  # key: /etc/panama/server.key
  # client_certificates: optional

# Where the server is managed. To let other machines reach it, use HTTPS, or an
# SSH tunnel. Otherwise plain_http must be true, as a reminder that anyone
# watching the network could steal an administrator's secret.
#
# certificate and key are as above. client_certificates is off unless you change
# it, because browsers would interrupt people to ask for one.
#
# ui is for managing it with a browser: "on", "off", or a directory with files to
# use in place of the ones that are built in.
management:
  listen: 127.0.0.1:8481
  plain_http: false
  ui: "on"

# Where Prometheus and the like can read /metrics. It asks nobody who they are, and
# tells them the names of everything here, so think before letting other machines
# reach it. An empty address turns it off. Each group's own metrics are also on
# the management port, for anyone who can sign in.
metrics:
  listen: 127.0.0.1:8482

# CAs whose certificates can identify clients. This is only about clients: do not
# list a public CA, nor the server's own unless it issues certificates to clients
# too. The name is for referring to it when registering an account's
# certificates. revocation_list is optional.
client_cas: []
#  - name: corporate
#    certificate: /etc/panama/corporate-ca.crt
#    revocation_list: /etc/panama/corporate-ca.crl

# Networks from which secrets are accepted over plain HTTP, such as 10.0.0.0/8.
# This machine always is. If a reverse proxy runs here, everything that comes
# through it is too, so the proxy must do the checking.
trusted_networks: []

# Networks from which accounts can say who they are without proving it, such as
# 10.1.0.0/16. This is for networks that are themselves the security: anybody
# there can pass for any account whose own record allows it (stated_identity).
# Administrators and people always have to prove it, and so does everybody
# elsewhere. What connects from this machine to 127.0.0.1 is not included unless you
# list 127.0.0.0/8, and by its other addresses it is like any other. Never list a
# network that has a reverse proxy to this server, because everybody who uses that
# would seem to be there.
stated_identity_networks: []

# The largest file to accept. null means no limit.
max_file_bytes: null

# How long to keep uploads that are never finished or published.
staging_days: 7

# How much each account may have in its staging area, unless its own record says
# otherwise. null means no limit.
staging_quota_bytes: null

# A file that is already held need not be sent again. Look for it in the
# account's own "group", on the whole "server", or not at all ("off").
upload_shortcut: group

# How long until somebody should confirm that a new subscription is still needed.
# Nothing happens if nobody does, except that it is flagged. 0 means never.
review_months: 12

# How long to keep the record of each message: who sent it, and who collected it
# and when. It is kept in any case while the file itself is.
record_days: 400

# If the clock jumps by this much, or the server was off for as long, Panama raises
# an alert. It then deletes nothing that is due only by the new time, until an
# administrator accepts it, or for as long as clock_wait_hours. 0 turns off the
# first, and makes the second for ever.
clock_jump_hours: 24
clock_wait_hours: 72

# How often to read every stored file, to see that the disk has not damaged it. 0
# means never.
integrity_scan_days: 30

# How much of the disk to leave free. When an upload would leave less, Panama
# removes files that are older than their channel's min_days to make room,
# starting with those that everybody has collected. Of the others, the nearest to
# its channel's max_days goes first. If that is not enough, it removes nothing,
# and refuses the upload.
#
# So the disk will fill up to this point, and stay there. Give Panama a disk or
# partition of its own, or leave enough here for whatever shares it.
free_space_floor_percent: 10
`

// maxStagingDays is ten years. Far beyond that a time.Duration overflows, and
// everything staged would expire at once.
const maxStagingDays = 3650

// Default returns the configuration of a server without a file.
func Default() Config {
	var c Config
	c.Transfer.Listen = "127.0.0.1:8480"
	c.Management.Listen, c.Management.UI = "127.0.0.1:8481", "on"
	c.StagingDays = 7
	c.Metrics.Listen = "127.0.0.1:8482"
	c.ReviewMonths = 12
	c.RecordDays = 400
	c.ScanDays = 30
	c.ClockJump = 24
	c.ClockWait = 72
	c.UploadShortcut = "group"
	c.FreeSpaceFloor = 10
	c.Transfer.ClientCertificates, c.Management.ClientCertificates = "off", "off"
	return c
}

// Load reads a file.
func Load(path string) (Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return Config{}, err
	}
	defer f.Close()
	c, err := Read(f)
	if err != nil {
		return c, fmt.Errorf("%s: %w", path, err)
	}
	// Other files are named relative to this one.
	files := []*string{&c.Transfer.Certificate, &c.Transfer.Key, &c.Management.Certificate, &c.Management.Key}
	for i := range c.ClientCAs {
		files = append(files, &c.ClientCAs[i].Certificate, &c.ClientCAs[i].RevocationList)
	}
	for _, name := range files {
		if *name != "" && !filepath.IsAbs(*name) {
			*name = filepath.Join(filepath.Dir(path), *name)
		}
	}
	return c, nil
}

// Read reads and checks a configuration.
func Read(r io.Reader) (Config, error) {
	c := Default()
	c.Transfer.ClientCertificates, c.Management.ClientCertificates = "", "" // check decides
	d := yaml.NewDecoder(r)
	d.KnownFields(true) // a misspelt setting must not be ignored
	if err := d.Decode(&c); err != nil && !errors.Is(err, io.EOF) {
		return c, err
	}
	if err := d.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return c, errors.New("the file must have only one YAML document")
	}
	return c, c.check()
}

func (c *Config) check() error {
	if err := errors.Join(c.Transfer.check("transfer", "optional"), c.Management.check("management", "off")); err != nil {
		return err
	}
	if c.Management.Certificate == "" && !c.Management.PlainHTTP && !local(c.Management.Listen) {
		return fmt.Errorf("management: other machines may be able to reach %s, and anyone watching the network could steal an administrator's secret; give it a certificate, listen on 127.0.0.1, or accept the risk with plain_http: true", c.Management.Listen)
	}
	if c.Management.Certificate != "" && c.Management.PlainHTTP {
		return errors.New("management: plain_http cannot be true with a certificate, which means HTTPS")
	}
	if _, _, err := net.SplitHostPort(c.Metrics.Listen); err != nil && c.Metrics.Listen != "" {
		return fmt.Errorf("metrics: listen: %q is not an address and port, such as 127.0.0.1:8482", c.Metrics.Listen)
	}
	seen := map[string]bool{}
	for _, ca := range c.ClientCAs {
		if err := model.CheckName(ca.Name); err != nil {
			return fmt.Errorf("client_cas: %w", err)
		} else if seen[ca.Name] {
			return fmt.Errorf("client_cas: there are two called %q", ca.Name)
		} else if ca.Certificate == "" {
			return fmt.Errorf("client_cas: %s has no certificate", ca.Name)
		}
		seen[ca.Name] = true
	}
	if len(seen) > 0 && c.Transfer.Certificates() == api.NoCertificates && c.Management.Certificates() == api.NoCertificates {
		return errors.New("client_cas has no effect, because neither port accepts certificates from clients")
	}
	var err error
	if c.trusted, err = networks("trusted_networks", c.TrustedNetworks); err != nil {
		return err
	}
	if c.believed, err = networks("stated_identity_networks", c.StatedNetworks); err != nil {
		return err
	}
	for _, p := range c.believed {
		if p.Bits() == 0 {
			return fmt.Errorf("stated_identity_networks: %s is every address there is, so anybody at all could pass for others", p)
		}
	}
	switch {
	case c.MaxFileBytes != nil && *c.MaxFileBytes < 1:
		return errors.New("max_file_bytes must be at least 1, or null for no limit")
	case c.StagingDays < 1 || c.StagingDays > maxStagingDays:
		return fmt.Errorf("staging_days must be from 1 to %d", maxStagingDays)
	case c.StagingQuota != nil && *c.StagingQuota < 0:
		return errors.New("staging_quota_bytes cannot be negative; use null for no limit")
	case c.ReviewMonths < 0 || c.ReviewMonths > 120:
		return errors.New("review_months must be from 0 to 120")
	case c.RecordDays < 1 || c.RecordDays > catalogue.MaxRetentionDays:
		return fmt.Errorf("record_days must be from 1 to %d", catalogue.MaxRetentionDays)
	case c.ScanDays < 0 || c.ScanDays > catalogue.MaxRetentionDays:
		return fmt.Errorf("integrity_scan_days must be from 0 to %d", catalogue.MaxRetentionDays)
	case c.ClockJump < 0 || c.ClockJump > 24*catalogue.MaxRetentionDays:
		return fmt.Errorf("clock_jump_hours must be from 0 to %d", 24*catalogue.MaxRetentionDays)
	case c.ClockWait < 0 || c.ClockWait > 24*catalogue.MaxRetentionDays:
		return fmt.Errorf("clock_wait_hours must be from 0 to %d", 24*catalogue.MaxRetentionDays)
	case !(c.FreeSpaceFloor >= 0 && c.FreeSpaceFloor <= 100):
		return errors.New("free_space_floor_percent must be from 0 to 100")
	}
	if _, ok := shortcuts[c.UploadShortcut]; !ok {
		return fmt.Errorf("upload_shortcut: %q is not group, server or off", c.UploadShortcut)
	}
	return nil
}

func networks(setting string, list []string) (out []netip.Prefix, err error) {
	for _, n := range list {
		p, err := netip.ParsePrefix(n)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a network, such as 10.0.0.0/8", setting, n)
		}
		if p != p.Masked() {
			return nil, fmt.Errorf("%s: %s has bits set beyond its length; did you mean %s?", setting, p, p.Masked())
		}
		out = append(out, p)
	}
	return out, nil
}

// check checks a port, and fills in what depends on whether it uses HTTPS.
func (p *Port) check(name, byDefault string) error {
	if _, _, err := net.SplitHostPort(p.Listen); err != nil {
		return fmt.Errorf("%s: listen: %q is not an address and port, such as 127.0.0.1:8480", name, p.Listen)
	}
	if (p.Certificate == "") != (p.Key == "") {
		return fmt.Errorf("%s: a certificate and key must be given together", name)
	}
	https := p.Certificate != ""
	if p.ClientCertificates == "" {
		if p.ClientCertificates = "off"; https {
			p.ClientCertificates = byDefault
		}
	}
	mode, ok := clientCertificates[p.ClientCertificates]
	if !ok {
		return fmt.Errorf("%s: client_certificates: %q is not off, optional or required", name, p.ClientCertificates)
	}
	if mode != api.NoCertificates && !https {
		return fmt.Errorf("%s: client_certificates: clients can only use certificates with HTTPS, which needs a certificate and key for the server", name)
	}
	return nil
}

var shortcuts = map[string]catalogue.Shortcut{
	"group": catalogue.ShortcutGroup, "server": catalogue.ShortcutServer, "off": catalogue.ShortcutOff,
}

// local reports whether only this machine can reach an address.
func local(listen string) bool {
	host, _, _ := net.SplitHostPort(listen)
	ip, err := netip.ParseAddr(host)
	return host == "localhost" || err == nil && ip.Unmap().IsLoopback()
}

// Trusted lists the networks from which secrets are accepted over plain HTTP.
func (c Config) Trusted() []netip.Prefix { return c.trusted }

// Believed lists the networks from which accounts need not prove who they are.
func (c Config) Believed() []netip.Prefix { return c.believed }

// IntegrityScan is how often to check each stored file, or zero for never.
func (c *Config) IntegrityScan() time.Duration { return time.Duration(c.ScanDays) * 24 * time.Hour }

// Settings are the limits for the core.
func (c Config) Settings() core.Settings {
	s := core.DefaultSettings
	if c.MaxFileBytes != nil {
		s.MaxFile = *c.MaxFileBytes
	}
	s.StagingLife = time.Duration(c.StagingDays) * 24 * time.Hour
	s.StagingQuota = c.StagingQuota
	s.ReviewMonths = c.ReviewMonths
	s.ClockJump = time.Duration(c.ClockJump) * time.Hour
	s.ClockWait = time.Duration(c.ClockWait) * time.Hour
	s.RecordLife = time.Duration(c.RecordDays) * 24 * time.Hour
	s.Shortcut = shortcuts[c.UploadShortcut]
	s.MinFree = c.FreeSpaceFloor / 100
	return s
}

// Map returns all of the settings by the names that they have in the file. They
// include paths of files, but nothing that is in those.
func (c Config) Map() (out map[string]any, err error) {
	b, err := yaml.Marshal(c)
	if err != nil {
		return nil, err
	}
	return out, yaml.Unmarshal(b, &out)
}
