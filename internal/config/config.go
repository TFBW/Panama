// Package config reads the server's configuration file.
package config

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/TFBW/Panama/internal/catalogue"
	"github.com/TFBW/Panama/internal/core"
)

// Config is what the file says. Default has the values of anything left out.
type Config struct {
	Transfer struct {
		Listen string `yaml:"listen"`
	} `yaml:"transfer"`
	Management struct {
		Listen    string `yaml:"listen"`
		PlainHTTP bool   `yaml:"plain_http"`
	} `yaml:"management"`
	TrustedNetworks []string `yaml:"trusted_networks"`
	MaxFileBytes    *int64   `yaml:"max_file_bytes"`
	StagingDays     int      `yaml:"staging_days"`
	StagingQuota    *int64   `yaml:"staging_quota_bytes"`
	UploadShortcut  string   `yaml:"upload_shortcut"`
	FreeSpaceFloor  float64  `yaml:"free_space_floor_percent"`

	networks []netip.Prefix
}

// Example is a file that says the same as Default, with explanations.
const Example = `# Panama server configuration. Restart the server after changing it.
# Everything is optional; these are the defaults.

# Where producers and consumers connect.
transfer:
  listen: 127.0.0.1:8480

# Where the server is managed. To manage it from elsewhere, an SSH tunnel is
# safest. To listen on an address that other machines can reach, plain_http must
# be true, as a reminder that anyone watching the network could steal an
# administrator's secret.
management:
  listen: 127.0.0.1:8481
  plain_http: false

# Networks from which secrets are accepted over plain HTTP, such as 10.0.0.0/8.
# This machine always is. If a reverse proxy runs here, everything that comes
# through it is too, so the proxy must do the checking.
trusted_networks: []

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

# Refuse uploads that would leave less of the disk free than this.
free_space_floor_percent: 10
`

// maxStagingDays is ten years. Far beyond that a time.Duration overflows, and
// everything staged would expire at once.
const maxStagingDays = 3650

// Default returns the configuration of a server without a file.
func Default() Config {
	var c Config
	c.Transfer.Listen = "127.0.0.1:8480"
	c.Management.Listen = "127.0.0.1:8481"
	c.StagingDays = 7
	c.UploadShortcut = "group"
	c.FreeSpaceFloor = 10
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
	return c, nil
}

// Read reads and checks a configuration.
func Read(r io.Reader) (Config, error) {
	c := Default()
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
	for _, listen := range []string{c.Transfer.Listen, c.Management.Listen} {
		if _, _, err := net.SplitHostPort(listen); err != nil {
			return fmt.Errorf("listen: %q is not an address and port, such as 127.0.0.1:8480", listen)
		}
	}
	if !c.Management.PlainHTTP && !local(c.Management.Listen) {
		return fmt.Errorf("management: other machines may be able to reach %s, and anyone watching the network could steal an administrator's secret; listen on 127.0.0.1, or accept the risk with plain_http: true", c.Management.Listen)
	}
	for _, n := range c.TrustedNetworks {
		p, err := netip.ParsePrefix(n)
		if err != nil {
			return fmt.Errorf("trusted_networks: %q is not a network, such as 10.0.0.0/8", n)
		}
		if p != p.Masked() {
			return fmt.Errorf("trusted_networks: %s has bits set beyond its length; did you mean %s?", p, p.Masked())
		}
		c.networks = append(c.networks, p)
	}
	switch {
	case c.MaxFileBytes != nil && *c.MaxFileBytes < 1:
		return errors.New("max_file_bytes must be at least 1, or null for no limit")
	case c.StagingDays < 1 || c.StagingDays > maxStagingDays:
		return fmt.Errorf("staging_days must be from 1 to %d", maxStagingDays)
	case c.StagingQuota != nil && *c.StagingQuota < 0:
		return errors.New("staging_quota_bytes cannot be negative; use null for no limit")
	case !(c.FreeSpaceFloor >= 0 && c.FreeSpaceFloor <= 100):
		return errors.New("free_space_floor_percent must be from 0 to 100")
	}
	if _, ok := shortcuts[c.UploadShortcut]; !ok {
		return fmt.Errorf("upload_shortcut: %q is not group, server or off", c.UploadShortcut)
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
func (c Config) Trusted() []netip.Prefix { return c.networks }

// Settings are the limits for the core.
func (c Config) Settings() core.Settings {
	s := core.DefaultSettings
	if c.MaxFileBytes != nil {
		s.MaxFile = *c.MaxFileBytes
	}
	s.StagingLife = time.Duration(c.StagingDays) * 24 * time.Hour
	s.StagingQuota = c.StagingQuota
	s.Shortcut = shortcuts[c.UploadShortcut]
	s.MinFree = c.FreeSpaceFloor / 100
	return s
}
