// Package config loads gha-scaleset configuration from (lowest to highest
// precedence) built-in defaults, an optional YAML file, and CLI flags.
//
// Every option is declared once in the options table (options.go); that table
// drives defaults, the --dotted.flag names and the JSON Schema, so they cannot
// drift apart.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config is the full daemon configuration.
type Config struct {
	ScaleSet `yaml:",inline"`

	App     AppConfig     `yaml:"app"`
	Token   string        `yaml:"token"`
	Run     RunnerConfig  `yaml:"runner"`
	Volumes VolumesConfig `yaml:"volumes"`

	// Limits: total CPU/memory of all runners (root: server-wide slice
	// gha-runners.slice; profile: its own sub-slice, may only lower).
	Limits LimitsConfig `yaml:"limits"`

	Global `yaml:",inline"`

	// Aux profiles: name -> raw overrides of any non-global key (see profiles.go).
	Aux map[string]yaml.Node `yaml:"aux,omitempty"`
}

// ScaleSet: which CI pool this profile registers and how many runners.
type ScaleSet struct {
	// Driver selects the CI system (github; more later). Per profile.
	Driver      string   `yaml:"driver"`
	URL         string   `yaml:"url"`
	Name        string   `yaml:"name"`
	Labels      []string `yaml:"labels"`
	RunnerGroup string   `yaml:"runnerGroup"`
	MinRunners  int      `yaml:"minRunners"`
	MaxRunners  int      `yaml:"maxRunners"`
}

// Global: root-only settings (one per daemon/host).
type Global struct {
	// Host: what the server has and keeps for itself (rfc GHA-011).
	Host HostConfig `yaml:"host"`
	// User: after the root setup phase, run as this user (rfc GHA-009).
	// "" = stay root.
	User          string              `yaml:"user"`
	Network       NetworkConfig       `yaml:"network"`
	LogLevel      string              `yaml:"logLevel"`
	LogFormat     string              `yaml:"logFormat"`
	Metrics       MetricsConfig       `yaml:"metrics"`
	RegistryCache RegistryCacheConfig `yaml:"registryCache"`
	DNS           DNSConfig           `yaml:"dns"`
}

// DNSConfig is the runner DNS forwarder (rfc GHA-018). Global: one
// forwarder per host; its upstreams and cache are the same for every runner
// config (runner.dns chooses whether and how runners use it).
type DNSConfig struct {
	Enabled       bool           `yaml:"enabled"`
	Listen        string         `yaml:"listen"`
	Control       string         `yaml:"control"`
	Upstreams     []string       `yaml:"upstreams"`
	Timeout       Duration       `yaml:"timeout"`
	Attempts      int            `yaml:"attempts"`
	CheckInterval Duration       `yaml:"checkInterval"`
	Cache         DNSCacheConfig `yaml:"cache"`
}

// DNSCacheConfig bounds the forwarder's cache.
type DNSCacheConfig struct {
	MaxEntries  int      `yaml:"maxEntries"`
	MinTTL      Duration `yaml:"minTTL"`
	MaxTTL      Duration `yaml:"maxTTL"`
	NegativeTTL Duration `yaml:"negativeTTL"`
	ServeStale  Duration `yaml:"serveStale"`
}

// RunnerDNS: how one runner config's runners resolve names (rfc GHA-018).
type RunnerDNS struct {
	Use      string `yaml:"use"` // forwarder | host
	Fallback bool   `yaml:"fallback"`
	AAAA     string `yaml:"aaaa"` // onlyIfNoA | strip | pass
}

// UsesForwarder: this runner config's runners use the DNS forwarder.
func (r RunnerConfig) UsesForwarder() bool { return r.DNS.Use == "forwarder" }

// HostConfig: capacity (0 = detected) minus reserve = what runner mins may
// book (rfc GHA-011).
type HostConfig struct {
	Capacity HostResources `yaml:"capacity"`
	Reserve  HostResources `yaml:"reserve"`
}

// HostResources: cpus (cores), memoryMB, diskMB.
type HostResources struct {
	CPUs     float64 `yaml:"cpus"`
	MemoryMB int64   `yaml:"memoryMB"`
	DiskMB   int64   `yaml:"diskMB"`
}

// Resources: per-runner guarantee (min: admission + kernel floors) and
// limits (max), rfc GHA-011.
type Resources struct {
	Min ResourceMin `yaml:"min"`
	Max ResourceMax `yaml:"max"`
}

// ResourceMin: 0 = no guarantee (nothing booked).
type ResourceMin struct {
	CPUs     float64 `yaml:"cpus"`
	MemoryMB int64   `yaml:"memoryMB"`
	DiskMB   int64   `yaml:"diskMB"`
}

// ResourceMax: 0 = unlimited (cpus, diskMB, io*); memoryMB is required.
type ResourceMax struct {
	CPUs        float64 `yaml:"cpus"`
	MemoryMB    int64   `yaml:"memoryMB"`
	DiskMB      int64   `yaml:"diskMB"` // ext4 image of this size (0 = no cap)
	Pids        int64   `yaml:"pids"`
	IOReadMBps  int64   `yaml:"ioReadMBps"`
	IOWriteMBps int64   `yaml:"ioWriteMBps"`
	IOReadIOPS  int64   `yaml:"ioReadIOPS"`
	IOWriteIOPS int64   `yaml:"ioWriteIOPS"`
}

// Guaranteed reports whether any min is set (admission applies).
func (r Resources) Guaranteed() bool {
	return r.Min.CPUs > 0 || r.Min.MemoryMB > 0 || r.Min.DiskMB > 0
}

// LimitsConfig caps all runners of a level together (0 = no cap).
type LimitsConfig struct {
	CPUs     float64 `yaml:"cpus"`
	MemoryMB int64   `yaml:"memoryMB"`
}

// NetworkConfig is the runner firewall's only setting (rfc GHA-009):
// destinations inside the blocked private ranges runners may reach.
type NetworkConfig struct {
	Allow []string `yaml:"allow"`
}

// MetricsConfig controls the Prometheus endpoint (global).
type MetricsConfig struct {
	// Listen address for /metrics, /healthz, /readyz, e.g. 127.0.0.1:9464. Empty disables.
	Listen string `yaml:"listen"`
	// PerRun: optional per-workflow-run job histograms (rfc GHA-013).
	PerRun PerRunMetrics `yaml:"perRun"`
	// RunLabels: workflow_run_id, job_id, event on every runner series.
	RunLabels bool `yaml:"runLabels"`
	// Exemplars: run id exemplars on the job histograms (OpenMetrics).
	Exemplars bool `yaml:"exemplars"`
	// NativeHistograms: native form next to the classic _bucket series.
	NativeHistograms bool `yaml:"nativeHistograms"`
}

// PerRunMetrics: gha_scaleset_run_job_* histograms labelled with
// workflow_run_id. Off by default (high cardinality).
type PerRunMetrics struct {
	Enabled bool     `yaml:"enabled"`
	TTL     Duration `yaml:"ttl"`     // drop a job's series this long after it ended
	MaxRuns int      `yaml:"maxRuns"` // cap on distinct runs kept; oldest dropped first
}

// RegistryCacheConfig is the registry cache (rfc GHA-006). Global: one registry cache
// per host serves every profile; profiles choose which registries go through
// it with runner.registries.
type RegistryCacheConfig struct {
	Enabled bool `yaml:"enabled"`
	// Listen is the address runners reach (the gha-ci gateway IP).
	Listen string `yaml:"listen"`
	// Control is the daemon <-> registry cache unix socket.
	Control string `yaml:"control"`
	// Dir is the cache root.
	Dir             string        `yaml:"dir"`
	Storage         CacheStorage  `yaml:"storage"`
	Eviction        CacheEviction `yaml:"eviction"`
	UpstreamTimeout Duration      `yaml:"upstreamTimeout"`
	// StaleOnError: serve cached images while their registry is unreachable
	// (public images to anyone, private ones only to a runner that pulled them).
	StaleOnError bool     `yaml:"staleOnError"`
	StaleMaxAge  Duration `yaml:"staleMaxAge"`
	// Rules override the defaults above per image (rfc GHA-010): first rule
	// whose match regexp matches "<registry>/<repo>" wins.
	Rules []CacheRule `yaml:"rules"`
}

// CacheRule overrides cache settings for matching images (rfc GHA-010).
// Unset fields keep the registryCache defaults.
type CacheRule struct {
	Match           string        `yaml:"match" json:"match"`
	Eviction        *RuleEviction `yaml:"eviction,omitempty" json:"eviction,omitempty"`
	StaleOnError    *bool         `yaml:"staleOnError,omitempty" json:"staleOnError,omitempty"`
	StaleMaxAge     *Duration     `yaml:"staleMaxAge,omitempty" json:"staleMaxAge,omitempty"`
	UpstreamTimeout *Duration     `yaml:"upstreamTimeout,omitempty" json:"upstreamTimeout,omitempty"`
	Cache           *bool         `yaml:"cache,omitempty" json:"cache,omitempty"`
}

// RuleEviction is the per-image part of eviction: a TTL or a pin.
type RuleEviction struct {
	MaxAge *Duration `yaml:"maxAge,omitempty" json:"maxAge,omitempty"`
	Pin    bool      `yaml:"pin,omitempty" json:"pin,omitempty"`
}

// CacheStorage bounds the cache.
type CacheStorage struct {
	Limit       string `yaml:"limit"` // e.g. 50GiB; empty = default rule
	Cap         string `yaml:"cap"`   // hard | soft
	Preallocate bool   `yaml:"preallocate"`
	Image       string `yaml:"image"` // backing file for cap: hard
}

// CacheEviction configures the sweeper.
type CacheEviction struct {
	Strategy      string   `yaml:"strategy"`
	HighWater     int      `yaml:"highWater"`
	LowWater      int      `yaml:"lowWater"`
	SweepInterval Duration `yaml:"sweepInterval"`
	MaxAge        Duration `yaml:"maxAge"`
	Exclude       []string `yaml:"exclude"`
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
	Image   string `yaml:"image"`
	Runtime string `yaml:"runtime"`
	// AllowedRuntimes (root only, rfc GHA-017): the runtimes any profile may
	// use. Runtimes other than sysbox-runc let a job reach the host unless
	// confined; listing them is the admin's acknowledgement.
	AllowedRuntimes []string  `yaml:"allowedRuntimes"`
	Network         string    `yaml:"network"`
	Resources       Resources `yaml:"resources"` // rfc GHA-011
	// Priority: who gets room first when several profiles wait for it
	// (higher first; ties FIFO).
	Priority       int    `yaml:"priority"`
	RegistryMirror string `yaml:"registryMirror"`
	// Registries routed through the registry cache (when registryCache.enabled), e.g.
	// [docker.io, ghcr.io]. Empty/null = all pulls go direct to upstream.
	Registries []string       `yaml:"registries"`
	Timeouts   RunnerTimeouts `yaml:"timeouts"` // rfc GHA-026
	NamePrefix string         `yaml:"namePrefix"`
	DNS        RunnerDNS      `yaml:"dns"` // rfc GHA-018
}

// RunnerTimeouts bound a runner's life (rfc GHA-026); 0 = off where noted.
type RunnerTimeouts struct {
	Start     Duration `yaml:"start"`     // created -> its job started (0 = off)
	Job       Duration `yaml:"job"`       // job started -> done
	Idle      Duration `yaml:"idle"`      // never got a job (was runner.idleTimeout)
	Lifetime  Duration `yaml:"lifetime"`  // from creation, hard (was runner.maxLifetime)
	Stop      Duration `yaml:"stop"`      // one removal attempt
	Admission Duration `yaml:"admission"` // waiting for room: warning (was runner.resources.maxWait)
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

// MarshalJSON renders the duration as a string ("168h0m0s").
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(d.String()) }

// Set parses a Go duration string.
func (d *Duration) Set(s string) error {
	v, err := ParseDuration(s)
	if err != nil {
		return err
	}
	d.Duration = v
	return nil
}

// ParseDuration is time.ParseDuration plus a "d" (24h) unit: "7d", "1d12h".
func ParseDuration(s string) (time.Duration, error) {
	in := strings.TrimSpace(s)
	var days float64
	if i := strings.Index(in, "d"); i > 0 {
		n, err := strconv.ParseFloat(in[:i], 64)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		days, in = n, in[i+1:]
	}
	var rest time.Duration
	if in != "" {
		v, err := time.ParseDuration(in)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q: %w", s, err)
		}
		rest = v
	} else if days == 0 {
		return 0, fmt.Errorf("invalid duration %q", s)
	}
	return time.Duration(days*24*float64(time.Hour)) + rest, nil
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
	b, err := ReadFile(path)
	if err != nil {
		return err
	}
	if b, err = renameDeprecatedYAML(b, path); err != nil {
		return err
	}
	if err := checkRemovedYAML(b, path); err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(c); err != nil && !errors.Is(err, io.EOF) { // empty file is fine
		return fmt.Errorf("parse %s: %w", path, err)
	}
	return nil
}

const placeholderKey = "-----BEGIN PRIVATE KEY-----\n(not read in registry cache mode)\n-----END PRIVATE KEY-----\n"

// Finalize finalizes c as the root ("default") profile.
func (c *Config) Finalize() error { return c.finalize(DefaultProfile, false) }

// finalize derives dependent defaults, reads the App key and validates.
// finalize: skipSecrets (registry cache mode) never reads the GitHub App key file.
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
		// RegistryCache mode: never read the GitHub App key (the registry cache user can't
		// and mustn't); validation treats the key as present.
		c.App.PrivateKey = placeholderKey
	} else if c.App.PrivateKeyFile != "" {
		k, err := ReadFile(c.App.PrivateKeyFile)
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
	if c.DNS.Upstreams != nil {
		n.DNS.Upstreams = append([]string{}, c.DNS.Upstreams...)
	}
	n.Volumes = c.Volumes.clone()
	n.Aux = nil
	return &n
}

// Validate checks the configuration for errors.
func (c *Config) Validate() error {
	var errs []error
	for _, check := range []func() []error{c.validateIdentity, c.App.validate(c.Token), c.validateRunner, c.Volumes.validate} {
		errs = append(errs, check()...)
	}
	return errors.Join(errs...) // global keys: validateGlobal
}

func (c *Config) validateIdentity() []error {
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
	return errs
}

// validate returns the credentials check: exactly one of a complete App or a token.
func (a AppConfig) validate(token string) func() []error {
	return func() []error {
		hasApp := a.ClientID != "" || a.InstallationID != 0 || a.PrivateKeyFile != "" || a.PrivateKey != ""
		switch {
		case hasApp && (a.ClientID == "" || a.InstallationID == 0 || a.PrivateKey == ""):
			return []error{errors.New("app: clientID, installationID and a private key (privateKeyFile or privateKey) are all required")}
		case !hasApp && token == "":
			return []error{errors.New("credentials: configure app (recommended) or token")}
		case hasApp && token != "":
			return []error{errors.New("credentials: both app and token are set; use one (a profile switching to a token clears the inherited App with `app: ~`)")}
		}
		return nil
	}
}

func (c *Config) validateRunner() []error {
	var errs []error
	r := c.Run
	if r.Image == "" {
		errs = append(errs, errors.New("runner.image: required"))
	}
	errs = append(errs, r.Resources.validate()...)
	if c.Limits.CPUs < 0 || c.Limits.MemoryMB < 0 {
		errs = append(errs, errors.New("limits: cpus and memoryMB >= 0"))
	}
	if mx := r.Resources.Max; c.Limits.CPUs > 0 && mx.CPUs > c.Limits.CPUs {
		errs = append(errs, fmt.Errorf("runner.resources.max.cpus=%g exceeds limits.cpus=%g (one runner could never start)", mx.CPUs, c.Limits.CPUs))
	}
	if mx := r.Resources.Max; c.Limits.MemoryMB > 0 && mx.MemoryMB > c.Limits.MemoryMB {
		errs = append(errs, fmt.Errorf("runner.resources.max.memoryMB=%d exceeds limits.memoryMB=%d (one runner could never start)", mx.MemoryMB, c.Limits.MemoryMB))
	}
	errs = append(errs, r.Timeouts.validate()...)
	return errs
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

// Handed holds file contents passed in by a privileged parent (rfc GHA-009:
// root-only config/key files read before dropping privileges).
var Handed map[string][]byte

// ReadFile reads a config-referenced file, preferring handed-over contents.
func ReadFile(path string) ([]byte, error) {
	if b, ok := Handed[path]; ok {
		return b, nil
	}
	return os.ReadFile(path)
}

func (r Resources) validate() []error {
	var errs []error
	for _, check := range []func() []error{r.Max.validate, r.Min.validate, r.validateMinVsMax} {
		errs = append(errs, check()...)
	}
	return errs
}

func (mx ResourceMax) validate() []error {
	var errs []error
	if mx.CPUs < 0 || mx.MemoryMB < 512 || mx.Pids < 0 {
		errs = append(errs, errors.New("runner.resources.max: cpus >= 0, memoryMB >= 512, pids >= 0"))
	}
	if mx.DiskMB < 0 || (mx.DiskMB > 0 && mx.DiskMB < 1024) {
		errs = append(errs, errors.New("runner.resources.max.diskMB: 0 (no cap) or >= 1024"))
	}
	if mx.IOReadMBps < 0 || mx.IOWriteMBps < 0 || mx.IOReadIOPS < 0 || mx.IOWriteIOPS < 0 {
		errs = append(errs, errors.New("runner.resources.max: ioReadMBps, ioWriteMBps, ioReadIOPS, ioWriteIOPS >= 0"))
	}
	return errs
}

func (mn ResourceMin) validate() []error {
	if mn.CPUs < 0 || mn.MemoryMB < 0 || mn.DiskMB < 0 {
		return []error{errors.New("runner.resources.min: cpus, memoryMB, diskMB >= 0")}
	}
	return nil
}

func (r Resources) validateMinVsMax() []error {
	var errs []error
	mn, mx := r.Min, r.Max
	if mx.CPUs > 0 && mn.CPUs > mx.CPUs {
		errs = append(errs, fmt.Errorf("runner.resources: min.cpus=%g > max.cpus=%g", mn.CPUs, mx.CPUs))
	}
	if mn.MemoryMB > mx.MemoryMB {
		errs = append(errs, fmt.Errorf("runner.resources: min.memoryMB=%d > max.memoryMB=%d", mn.MemoryMB, mx.MemoryMB))
	}
	// a disk guarantee must be capped to be bookable
	if mn.DiskMB > 0 && (mx.DiskMB == 0 || mn.DiskMB > mx.DiskMB) {
		errs = append(errs, fmt.Errorf("runner.resources: min.diskMB=%d needs max.diskMB >= it (the disk cap; set max.diskMB)", mn.DiskMB))
	}
	return errs
}

// validate: lifetime >= 5m, idle >= 1m; start and job, when set, at
// least 1m and below lifetime; stop >= 1s; admission >= 0.
func (t RunnerTimeouts) validate() []error {
	var errs []error
	if t.Lifetime.Duration < 5*time.Minute || t.Idle.Duration < time.Minute {
		errs = append(errs, errors.New("runner.timeouts: lifetime >= 5m and idle >= 1m"))
	}
	for _, x := range []struct {
		key string
		d   time.Duration
	}{{"start", t.Start.Duration}, {"job", t.Job.Duration}} {
		if x.d != 0 && (x.d < time.Minute || x.d > t.Lifetime.Duration) {
			errs = append(errs, fmt.Errorf("runner.timeouts.%s: 0 (off) or between 1m and lifetime (%s)", x.key, t.Lifetime.Duration))
		}
	}
	if t.Stop.Duration < time.Second {
		errs = append(errs, errors.New("runner.timeouts.stop: >= 1s"))
	}
	if t.Admission.Duration < 0 {
		errs = append(errs, errors.New("runner.timeouts.admission: >= 0"))
	}
	return errs
}
