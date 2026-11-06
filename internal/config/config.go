// Package config loads gha-scaleset configuration from (lowest to highest
// precedence) built-in defaults, an optional YAML file, and CLI flags.
//
// Every option is declared once in the options table (options.go); that table
// drives defaults, the --dotted.flag names and the JSON Schema, so they cannot
// drift apart.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the full daemon configuration.
type Config struct {
	// Driver selects the CI system (github; more later). Per profile.
	Driver      string   `yaml:"driver"`
	URL         string   `yaml:"url"`
	Name        string   `yaml:"name"`
	Labels      []string `yaml:"labels"`
	RunnerGroup string   `yaml:"runnerGroup"`
	MinRunners  int      `yaml:"minRunners"`
	MaxRunners  int      `yaml:"maxRunners"`

	App     AppConfig     `yaml:"app"`
	Token   string        `yaml:"token"`
	Run     RunnerConfig  `yaml:"runner"`
	Volumes VolumesConfig `yaml:"volumes"`

	// Global (root-only) settings.
	LogLevel  string        `yaml:"logLevel"`
	LogFormat string        `yaml:"logFormat"`
	Metrics   MetricsConfig `yaml:"metrics"`
	Gateway   GatewayConfig `yaml:"gateway"`

	// Aux profiles: name -> raw overrides of any non-global key (see profiles.go).
	Aux map[string]yaml.Node `yaml:"aux,omitempty"`
}

// MetricsConfig controls the Prometheus endpoint (global).
type MetricsConfig struct {
	// Listen address for /metrics, /healthz, /readyz, e.g. 127.0.0.1:9464. Empty disables.
	Listen string `yaml:"listen"`
}

// GatewayConfig is the registry gateway (rfc GHA-006). Global: one gateway
// per host serves every profile; profiles choose which registries go through
// it with runner.registries.
type GatewayConfig struct {
	Enabled bool `yaml:"enabled"`
	// Listen is the address runners reach (the gha-ci gateway IP).
	Listen string `yaml:"listen"`
	// Control is the daemon <-> gateway unix socket.
	Control string `yaml:"control"`
	// Dir is the cache root.
	Dir             string                `yaml:"dir"`
	Storage         GatewayStorage        `yaml:"storage"`
	Eviction        GatewayEviction       `yaml:"eviction"`
	UpstreamTimeout Duration              `yaml:"upstreamTimeout"`
	Anonymous       map[string]Credential `yaml:"anonymous,omitempty"`
}

// GatewayStorage bounds the cache.
type GatewayStorage struct {
	Limit       string `yaml:"limit"` // e.g. 50GiB; empty = default rule
	Cap         string `yaml:"cap"`   // hard | soft
	Preallocate bool   `yaml:"preallocate"`
	Image       string `yaml:"image"` // backing file for cap: hard
}

// GatewayEviction configures the sweeper.
type GatewayEviction struct {
	Strategy      string   `yaml:"strategy"`
	HighWater     int      `yaml:"highWater"`
	LowWater      int      `yaml:"lowWater"`
	SweepInterval Duration `yaml:"sweepInterval"`
	MaxAge        Duration `yaml:"maxAge"`
	Exclude       []string `yaml:"exclude"`
}

// Credential points at files holding a username and a password/token.
type Credential struct {
	UsernameFile string `yaml:"usernameFile"`
	PasswordFile string `yaml:"passwordFile"`
}

// AppConfig holds GitHub App credentials.
type AppConfig struct {
	ClientID       string `yaml:"clientID"`
	InstallationID int64  `yaml:"installationID"`
	PrivateKeyFile string `yaml:"privateKeyFile"`
	// PrivateKey: inline PEM (alternative to PrivateKeyFile; set exactly one).
	// After Finalize it always holds the effective key.
	PrivateKey string `yaml:"privateKey"`
}

// RunnerConfig controls how each per-job runner container is created.
type RunnerConfig struct {
	Image          string  `yaml:"image"`
	Runtime        string  `yaml:"runtime"`
	Network        string  `yaml:"network"`
	CPUs           float64 `yaml:"cpus"`
	MemoryMB       int64   `yaml:"memoryMB"`
	PidsLimit      int64   `yaml:"pidsLimit"`
	RegistryMirror string  `yaml:"registryMirror"`
	// Registries routed through the gateway (when gateway.enabled), e.g.
	// [docker.io, ghcr.io]. Empty/null = all pulls go direct to upstream.
	Registries  []string `yaml:"registries"`
	MaxLifetime Duration `yaml:"maxLifetime"`
	IdleTimeout Duration `yaml:"idleTimeout"`
	NamePrefix  string   `yaml:"namePrefix"`
}

// Duration is a time.Duration that (un)marshals as a Go duration string ("6h").
type Duration struct{ time.Duration }

// UnmarshalYAML parses a Go duration string.
func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	return d.Set(s)
}

// MarshalYAML renders the duration as a string.
func (d Duration) MarshalYAML() (any, error) { return d.String(), nil }

// Set parses a Go duration string.
func (d *Duration) Set(s string) error {
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid duration %q: %w", s, err)
	}
	d.Duration = v
	return nil
}

// Default returns a Config populated with built-in defaults only.
func Default() *Config {
	c := &Config{}
	for _, o := range options {
		if o.def != "" {
			if err := o.set(c, o.def); err != nil {
				panic(fmt.Sprintf("bad default for %s: %v", o.key, err))
			}
		}
	}
	return c
}

// LoadFile overlays a YAML file onto c. Unknown keys are an error.
func LoadFile(c *Config, path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) { // empty file is fine
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

const placeholderKey = "-----BEGIN PRIVATE KEY-----\n(not read in gateway mode)\n-----END PRIVATE KEY-----\n"

// Finalize finalizes c as the root ("default") profile.
func (c *Config) Finalize() error { return c.finalize(DefaultProfile, false) }

// finalize derives dependent defaults, reads the App key and validates.
// finalize: skipSecrets (gateway mode) never reads the GitHub App key file.
func (c *Config) finalize(profile string, skipSecrets bool) error {
	if c.Volumes == nil {
		c.Volumes = VolumesConfig{}
	}
	c.Volumes.applyDefaults()
	if c.Run.NamePrefix == "" {
		if profile == DefaultProfile {
			c.Run.NamePrefix = "gha-" + c.Name + "-"
		} else {
			c.Run.NamePrefix = "gha-" + profile + "-"
		}
	}
	if c.App.PrivateKeyFile != "" && c.App.PrivateKey != "" {
		return errors.New("app: set either privateKeyFile or privateKey (inline), not both " +
			"(a profile inherits the root's; override the other one with \"\" to switch)")
	}
	if c.App.PrivateKeyFile != "" && skipSecrets {
		// Gateway mode: never read the GitHub App key (the gateway user can't
		// and mustn't); validation treats the key as present.
		c.App.PrivateKey = placeholderKey
	} else if c.App.PrivateKeyFile != "" {
		k, err := os.ReadFile(c.App.PrivateKeyFile)
		if err != nil {
			return fmt.Errorf("read app private key: %w", err)
		}
		c.App.PrivateKey = string(k)
	}
	if c.App.PrivateKey != "" && !strings.Contains(c.App.PrivateKey, "PRIVATE KEY-----") {
		return errors.New("app: private key is not a PEM block (expected -----BEGIN ... PRIVATE KEY-----)")
	}
	return c.Validate()
}

// Load reads defaults + file, resolves profiles and returns the first active
// one (the root profile when it has a url). Used by tests and small tools.
func Load(path string) (*Config, error) {
	c := Default()
	if err := LoadFile(c, path); err != nil {
		return nil, err
	}
	r, err := Resolve(c, nil, nil)
	if err != nil {
		return nil, err
	}
	return r.Profiles[0].Config, nil
}

// clone returns an independent copy for building a profile (Aux dropped).
func (c *Config) clone() *Config {
	n := *c
	if c.Labels != nil {
		n.Labels = append([]string{}, c.Labels...)
	}
	if c.Run.Registries != nil {
		n.Run.Registries = append([]string{}, c.Run.Registries...)
	}
	n.Volumes = c.Volumes.clone()
	n.Aux = nil
	return &n
}

// Validate checks the configuration for errors.
func (c *Config) Validate() error {
	var errs []error
	if !knownDriver(c.Driver) {
		errs = append(errs, fmt.Errorf("driver: %q is not one of %s", c.Driver, strings.Join(Drivers, "|")))
	}
	if u, err := url.ParseRequestURI(c.URL); err != nil || u.Host == "" {
		errs = append(errs, fmt.Errorf("url: must be a full GitHub URL, e.g. https://github.com/org"))
	}
	if c.Name == "" {
		errs = append(errs, errors.New("name: required"))
	}
	for i, l := range c.Labels {
		if strings.TrimSpace(l) == "" {
			errs = append(errs, fmt.Errorf("labels[%d]: empty", i))
		}
	}
	if c.MinRunners < 0 || c.MaxRunners < 1 || c.MinRunners > c.MaxRunners {
		errs = append(errs, errors.New("minRunners/maxRunners: need 0 <= min <= max, max >= 1"))
	}
	hasApp := c.App.ClientID != "" || c.App.InstallationID != 0 || c.App.PrivateKeyFile != "" || c.App.PrivateKey != ""
	if hasApp && (c.App.ClientID == "" || c.App.InstallationID == 0 || c.App.PrivateKey == "") {
		errs = append(errs, errors.New("app: clientID, installationID and a private key (privateKeyFile or privateKey) are all required"))
	}
	if !hasApp && c.Token == "" {
		errs = append(errs, errors.New("credentials: configure app (recommended) or token"))
	}
	if hasApp && c.Token != "" {
		errs = append(errs, errors.New("credentials: both app and token are set; use one (a profile switching to a token clears the inherited App with `app: ~`)"))
	}
	r := c.Run
	if r.Image == "" {
		errs = append(errs, errors.New("runner.image: required"))
	}
	if r.CPUs < 0 || r.MemoryMB < 512 || r.PidsLimit < 0 {
		errs = append(errs, errors.New("runner: cpus >= 0, memoryMB >= 512, pidsLimit >= 0"))
	}
	errs = append(errs, c.Volumes.validate()...)
	if r.MaxLifetime.Duration < 5*time.Minute || r.IdleTimeout.Duration < time.Minute {
		errs = append(errs, errors.New("runner.maxLifetime >= 5m and idleTimeout >= 1m"))
	}
	return errors.Join(errs...) // global keys: validateGlobal
}

// AllLabels returns the scale set name plus labels, de-duplicated case-insensitively.
func (c *Config) AllLabels() []string {
	seen := map[string]bool{}
	out := []string{}
	for _, l := range append([]string{c.Name}, c.Labels...) {
		l = strings.TrimSpace(l)
		k := strings.ToLower(l)
		if l != "" && !seen[k] {
			seen[k] = true
			out = append(out, l)
		}
	}
	return out
}
