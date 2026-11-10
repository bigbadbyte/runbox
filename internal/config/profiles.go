package config

// Profiles: one gha-scaleset process can serve several GitHub connections
// (orgs, repos, Apps, installations). Each profile = one scale set + listener.
//
//   - The root of the config is the "default" profile. It is active only when
//     it has a url; otherwise it is just the template aux profiles inherit from.
//   - aux.<name> overrides any non-global key of the root, for that profile only
//     (YAML: aux: {gloss: {app: {installationID: 2}}}, flags: --aux.gloss.app.installationID 2,
//     env: GHA_SCALESET_AUX_GLOSS_APP_INSTALLATIONID=2).
//   - Precedence per profile: root (defaults < file < env < flags) < aux file < aux env < aux flags.
//   - Global keys (logLevel, logFormat, metrics.*, runner.runtime, runner.network) are root-only.
//   - Bounded keys: the root value is an absolute limit. Ceilings (maxRunners,
//     runner.cpus/memoryMB/pidsLimit/maxLifetime/idleTimeout) may only be lowered
//     by a profile; floors (minRunners) may only be raised.
//   - Runner bounds: the root minRunners/maxRunners are absolute. A profile may
//     only lower maxRunners and raise minRunners; all profiles together never run
//     more than the root maxRunners (enforced at runtime by a shared budget), and
//     the sum of profile minRunners must fit within it (checked here).

import (
	"bytes"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/netfw"
)

// DefaultProfile is the name of the root profile.
const DefaultProfile = "default"

var profileNameRE = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

// rootOnlyKeys are dotted keys an aux profile may not set.
func rootOnlyKeys() map[string]bool {
	m := map[string]bool{"aux": true}
	for _, o := range options {
		if o.rootOnly {
			m[o.key] = true
		}
	}
	return m
}

func checkRootOnly(n *yaml.Node, prefix string, ro map[string]bool) error {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := prefix + n.Content[i].Value
		if ro[k] {
			return fmt.Errorf("%s is global and can only be set at the root", k)
		}
		if err := checkRootOnly(n.Content[i+1], k+".", ro); err != nil {
			return err
		}
	}
	return nil
}

// AuxOverride is one aux value from the environment or the command line.
type AuxOverride struct {
	Profile, Key, Value, Source string
}

// Profile is one fully resolved, validated connection.
type Profile struct {
	ID string // "default" or the aux name. (Config.Name is the scale set name.)
	*Config
}

// Resolved is the complete runtime configuration.
type Resolved struct {
	LogLevel      string
	LogFormat     string
	MetricsListen string
	Metrics       MetricsConfig // root metrics.* (rfc GHA-013)
	GlobalMin     int           // root minRunners: floor for every profile
	GlobalMax     int           // root maxRunners: cap across all profiles together
	RegistryCache RegistryCacheConfig
	// rfc GHA-009 (root only)
	User     string        // drop to this user after the root phase ("" = stay root)
	Network  NetworkConfig // firewall exceptions
	Limits   LimitsConfig  // server-wide slice for all runners
	Host     HostConfig    // rfc GHA-011: capacity/reserve for runner mins
	Profiles []Profile     // root first (if active), then aux by name
	// rootCfg: the fully resolved root config (for -print-config of the
	// global keys; never used to run anything).
	rootCfg *Config
}

// Names returns the active profile names.
func (r *Resolved) Names() []string {
	out := make([]string, len(r.Profiles))
	for i, p := range r.Profiles {
		out[i] = p.ID
	}
	return out
}

func checkProfileName(n string) error {
	if n == DefaultProfile {
		return fmt.Errorf("aux profile name %q is reserved for the root profile", n)
	}
	if !profileNameRE.MatchString(n) {
		return fmt.Errorf("aux profile name %q: must match %s", n, profileNameRE)
	}
	return nil
}

func parseAuxKey(s string) (profile, key string, err error) {
	rest, ok := strings.CutPrefix(s, "aux.")
	if !ok {
		return "", "", fmt.Errorf("%q: not an aux key", s)
	}
	profile, key, ok = strings.Cut(rest, ".")
	if !ok || key == "" {
		return "", "", fmt.Errorf("%q: want aux.<profile>.<key>", s)
	}
	if err := checkProfileName(profile); err != nil {
		return "", "", err
	}
	if n, f, ok := parseVolumeKey(key); ok {
		if err := (&VolumesConfig{}).setVolumeField(n, f, probeValue(f)); err != nil {
			return "", "", fmt.Errorf("%q: %w", s, err)
		}
		return profile, key, nil
	}
	o, ok := optionByKey(key)
	if !ok {
		return "", "", fmt.Errorf("%q: unknown option %q", s, key)
	}
	if o.rootOnly {
		return "", "", fmt.Errorf("%q: %s is global and can only be set at the root", s, key)
	}
	return profile, key, nil
}

// ExtractAuxArgs pulls --aux.<profile>.<key> value (or =value) out of args and
// returns the remaining args for the regular flag parser.
func ExtractAuxArgs(args []string) ([]string, []AuxOverride, error) {
	var rest []string
	var out []AuxOverride
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		name := strings.TrimLeft(a, "-")
		if !strings.HasPrefix(a, "-") || !strings.HasPrefix(name, "aux.") {
			rest = append(rest, a)
			continue
		}
		name, val, hasVal := strings.Cut(name, "=")
		if !hasVal {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("flag -%s needs a value", name)
			}
			i++
			val = args[i]
		}
		p, k, err := parseAuxKey(name)
		if err != nil {
			return nil, nil, fmt.Errorf("flag: %w", err)
		}
		out = append(out, AuxOverride{Profile: p, Key: k, Value: val, Source: "flag --" + name})
	}
	return rest, out, nil
}

// probeValue is a syntactically valid value used to validate a key early.
func probeValue(field string) string {
	switch field {
	case "mode":
		return "r"
	case "unsafe":
		return "false"
	}
	return "/x"
}

// RootVolumeArgs pulls --volumes.<name>.<field> value out of args (root level).
func RootVolumeArgs(args []string) ([]string, []AuxOverride, error) {
	var rest []string
	var out []AuxOverride
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		name := strings.TrimLeft(a, "-")
		if !strings.HasPrefix(a, "-") || !strings.HasPrefix(name, "volumes.") {
			rest = append(rest, a)
			continue
		}
		name, val, hasVal := strings.Cut(name, "=")
		if !hasVal {
			if i+1 >= len(args) {
				return nil, nil, fmt.Errorf("flag -%s needs a value", name)
			}
			i++
			val = args[i]
		}
		n, f, ok := parseVolumeKey(name)
		if !ok {
			return nil, nil, fmt.Errorf("flag -%s: want --volumes.<name>.<field>", name)
		}
		if err := (&VolumesConfig{}).setVolumeField(n, f, probeValue(f)); err != nil {
			return nil, nil, fmt.Errorf("flag -%s: %w", name, err)
		}
		out = append(out, AuxOverride{Profile: DefaultProfile, Key: name, Value: val, Source: "flag --" + name})
	}
	return rest, out, nil
}

// RootVolumeEnv parses GHA_SCALESET_VOLUMES_<NAME>_<FIELD>.
func RootVolumeEnv(environ []string) ([]AuxOverride, error) {
	const prefix = "GHA_SCALESET_VOLUMES_"
	var out []AuxOverride
	var errs []error
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		n, f, ok := parseEnvVolume(rest)
		if !ok {
			errs = append(errs, fmt.Errorf("%s: want %s<NAME>_<HOSTPATH|MOUNTPATH|MODE|UNSAFE>", k, prefix))
			continue
		}
		out = append(out, AuxOverride{Profile: DefaultProfile, Key: "volumes." + n + "." + f, Value: v, Source: "env " + k})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out, errors.Join(errs...)
}

// ApplyRootVolumes applies root-level volume overrides (env first, then flags).
func ApplyRootVolumes(c *Config, env, flags []AuxOverride) error {
	if err := applyOverrides(c, DefaultProfile, env); err != nil {
		return err
	}
	return applyOverrides(c, DefaultProfile, flags)
}

// AuxEnv parses GHA_SCALESET_AUX_<PROFILE>_<KEY>=value entries ("_" in the
// profile part stands for "-"). The longest matching option suffix wins.
func AuxEnv(environ []string) ([]AuxOverride, error) {
	environ = renameDeprecatedAuxEnv(environ)
	if err := checkRemovedEnv(environ); err != nil {
		return nil, err
	}
	const prefix = "GHA_SCALESET_AUX_"
	var out []AuxOverride
	var errs []error
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		rest, ok := strings.CutPrefix(k, prefix)
		if !ok {
			continue
		}
		var best option
		bestLen := 0
		for _, o := range options {
			if o.rootOnly {
				continue
			}
			suf := "_" + envSuffix(o.key)
			if strings.HasSuffix(rest, suf) && len(rest) > len(suf) && len(suf) > bestLen {
				best, bestLen = o, len(suf)
			}
		}
		if pi := strings.Index(rest, "_VOLUMES_"); bestLen == 0 && pi > 0 {
			if n, f, ok := parseEnvVolume(rest[pi+len("_VOLUMES_"):]); ok {
				p := strings.ToLower(strings.ReplaceAll(rest[:pi], "_", "-"))
				if err := checkProfileName(p); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", k, err))
					continue
				}
				out = append(out, AuxOverride{Profile: p, Key: "volumes." + n + "." + f, Value: v, Source: "env " + k})
				continue
			}
		}
		if bestLen == 0 {
			errs = append(errs, fmt.Errorf("%s: no known option suffix (want %s<PROFILE>_<KEY>)", k, prefix))
			continue
		}
		p := strings.ToLower(strings.ReplaceAll(rest[:len(rest)-bestLen], "_", "-"))
		if err := checkProfileName(p); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", k, err))
			continue
		}
		out = append(out, AuxOverride{Profile: p, Key: best.key, Value: v, Source: "env " + k})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Source < out[j].Source })
	return out, errors.Join(errs...)
}

// overlayNode applies one aux YAML mapping onto a profile config. Only keys
// present in the node change (so `minRunners: 0` and `labels: []` override).
func overlayNode(c *Config, n *yaml.Node) error {
	if n.Kind == 0 { // aux: {name: } with nothing under it
		return nil
	}
	if n.Kind != yaml.MappingNode {
		return errors.New("must be a mapping")
	}
	if err := checkRootOnly(n, "", rootOnlyKeys()); err != nil {
		return err
	}
	// Explicit null (`key: ~` / `key: null`) means "do not inherit": reset that
	// key to its zero value. yaml.v3 alone would leave the inherited value in
	// place, so e.g. `app: ~` (switch a profile from the root's App to a token)
	// would silently keep the App.
	if err := clearNulls(c, n); err != nil {
		return err
	}
	b, err := yaml.Marshal(n)
	if err != nil {
		return err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	return dec.Decode(c)
}

// clearNulls zeroes the fields of c addressed by null values in n (recursively
// through mappings) and removes those entries from n, so the subsequent decode
// doesn't see them. Supported at every level: `app: ~`, `app: {privateKeyFile: ~}`,
// `labels: ~`, `volumes: {x: ~}` (drops an inherited volume), `runner: ~`.
func clearNulls(c *Config, n *yaml.Node) error {
	var walk func(path []string, m *yaml.Node) error
	walk = func(path []string, m *yaml.Node) error {
		kept := m.Content[:0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			k, v := m.Content[i], m.Content[i+1]
			p := append(append([]string{}, path...), k.Value)
			if v.Kind == yaml.ScalarNode && v.Tag == "!!null" {
				if err := zeroPath(c, p); err != nil {
					return err
				}
				continue
			}
			if v.Kind == yaml.MappingNode {
				if err := walk(p, v); err != nil {
					return err
				}
			}
			kept = append(kept, k, v)
		}
		m.Content = kept
		return nil
	}
	return walk(nil, n)
}

// zeroPath resets the config field at a YAML key path to its zero value.
func zeroPath(c *Config, path []string) error {
	key := strings.Join(path, ".")
	switch {
	case key == "app":
		c.App = AppConfig{}
		return nil
	case key == "runner":
		c.Run = RunnerConfig{}
		return nil
	case key == "volumes":
		c.Volumes = VolumesConfig{}
		return nil
	case len(path) == 2 && path[0] == "volumes":
		delete(c.Volumes, path[1])
		return nil
	case len(path) == 3 && path[0] == "volumes":
		// Reset one field; defaults (mountPath, mode) are re-applied by finalize.
		x, ok := c.Volumes[path[1]]
		if !ok {
			return nil
		}
		switch path[2] {
		case "hostPath":
			x.HostPath = ""
		case "mountPath":
			x.MountPath = ""
		case "mode":
			x.Mode = ""
		case "unsafe":
			x.Unsafe = false
		default:
			return fmt.Errorf("volumes.%s: unknown field %q", path[1], path[2])
		}
		c.Volumes[path[1]] = x
		return nil
	}
	o, ok := optionByKey(key)
	if !ok {
		return fmt.Errorf("%s: unknown key", key)
	}
	if o.rootOnly {
		return fmt.Errorf("%s is global and can only be set at the root", key)
	}
	return o.set(c, zeroValue(o))
}

func zeroValue(o option) string {
	switch o.kind {
	case kInt, kNumber:
		return "0"
	case kDuration:
		return "0s"
	case kBool:
		return "false"
	}
	return "" // strings; lists: "" clears
}

// Resolve builds and validates every active profile. root must already have
// defaults, file, env and flags applied (but not be finalized).
func Resolve(root *Config, env, flags []AuxOverride) (*Resolved, error) {
	return ResolveFor(HostCapabilities(), root, env, flags)
}

// ResolveWithoutSecrets resolves like Resolve but never reads secret files
// (the GitHub App key). For `gha-scaleset registry-cache`, which runs as an
// unprivileged user and only needs the registry cache section and runner.registries.
func ResolveWithoutSecrets(root *Config, env, flags []AuxOverride) (*Resolved, error) {
	return resolve(HostCapabilities(), root, env, flags, true)
}

// ResolveFor resolves against the capabilities of a given platform (tests).
func ResolveFor(caps Capabilities, root *Config, env, flags []AuxOverride) (*Resolved, error) {
	return resolve(caps, root, env, flags, false)
}

func resolve(caps Capabilities, root *Config, env, flags []AuxOverride, skipSecrets bool) (*Resolved, error) {
	if err := validateGlobal(root); err != nil {
		return nil, err
	}
	names := map[string]bool{}
	var errs []error
	for n := range root.Aux {
		if err := checkProfileName(n); err != nil {
			errs = append(errs, fmt.Errorf("aux: %w", err))
		}
		names[n] = true
	}
	for _, o := range append(append([]AuxOverride{}, env...), flags...) {
		names[o.Profile] = true
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	sorted := make([]string, 0, len(names))
	for n := range names {
		sorted = append(sorted, n)
	}
	sort.Strings(sorted)

	res := &Resolved{LogLevel: root.LogLevel, LogFormat: root.LogFormat, MetricsListen: root.Metrics.Listen, Metrics: root.Metrics,
		GlobalMin: root.MinRunners, GlobalMax: root.MaxRunners, RegistryCache: root.RegistryCache, rootCfg: root,
		User: root.User, Network: root.Network, Limits: root.Limits, Host: root.Host}
	if root.URL != "" || len(sorted) == 0 {
		p := root.clone()
		if err := p.finalize(DefaultProfile, skipSecrets); err != nil {
			errs = append(errs, prefixErr(DefaultProfile, err))
		} else {
			res.Profiles = append(res.Profiles, Profile{ID: DefaultProfile, Config: p})
		}
	}
	for _, n := range sorted {
		p := root.clone()
		// Never inherit the root's container name prefix: it would make two
		// profiles' runners indistinguishable by name (default: gha-<profile>-).
		p.Run.NamePrefix = ""
		if node, ok := root.Aux[n]; ok {
			if err := overlayNode(p, &node); err != nil {
				errs = append(errs, fmt.Errorf("aux.%s: %w", n, err))
				continue
			}
		}
		if err := applyOverrides(p, n, env); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := applyOverrides(p, n, flags); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := p.finalize(n, skipSecrets); err != nil {
			errs = append(errs, prefixErr("aux."+n, err))
			continue
		}
		res.Profiles = append(res.Profiles, Profile{ID: n, Config: p})
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	if err := crossCheck(res.Profiles); err != nil {
		return nil, err
	}
	if err := checkBounds(root, res); err != nil {
		return nil, err
	}
	var perrs []error
	for _, p := range res.Profiles {
		perrs = append(perrs, caps.check(p.ID, p.Config)...)
		for _, e := range checkRegistries(p.Config, root.RegistryCache) {
			perrs = append(perrs, prefixErr(profilePath(p.ID), e))
		}
	}
	if err := errors.Join(perrs...); err != nil {
		return nil, err
	}
	return res, nil
}

func profilePath(id string) string {
	if id == DefaultProfile {
		return DefaultProfile
	}
	return "aux." + id
}

// validateGlobal checks the root-only settings.
func validateGlobal(c *Config) error {
	var errs []error
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		errs = append(errs, fmt.Errorf("logLevel: %q not one of debug|info|warn|error", c.LogLevel))
	}
	switch c.LogFormat {
	case "text", "json":
	default:
		errs = append(errs, fmt.Errorf("logFormat: %q not one of text|json", c.LogFormat))
	}
	if c.MinRunners < 0 || c.MinRunners > c.MaxRunners || c.MaxRunners < 1 {
		errs = append(errs, errors.New("minRunners/maxRunners (root, absolute bounds): need 0 <= min <= max, max >= 1"))
	}
	if l := c.Metrics.Listen; l != "" {
		if _, port, err := net.SplitHostPort(l); err != nil || port == "" {
			errs = append(errs, fmt.Errorf("metrics.listen: %q is not host:port (e.g. 127.0.0.1:9464)", l))
		}
	}
	if pr := c.Metrics.PerRun; pr.Enabled && pr.TTL.Duration <= 0 {
		errs = append(errs, errors.New("metrics.perRun.ttl: must be > 0 when metrics.perRun.enabled"))
	}
	errs = append(errs, c.RegistryCache.validate()...)
	if u := c.User; u == "root" || u == "0" {
		errs = append(errs, errors.New("user: root is the default; leave it empty to stay root"))
	}
	if _, err := netfw.ParseAllowList(c.Network.Allow, netip.Prefix{}); err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func applyOverrides(c *Config, profile string, ovs []AuxOverride) error {
	for _, o := range ovs {
		if o.Profile != profile {
			continue
		}
		if n, f, ok := parseVolumeKey(o.Key); ok {
			if err := c.Volumes.setVolumeField(n, f, o.Value); err != nil {
				return fmt.Errorf("%s: %w", o.Source, err)
			}
			continue
		}
		opt, _ := optionByKey(o.Key)
		if err := opt.set(c, o.Value); err != nil {
			return fmt.Errorf("%s: %w", o.Source, err)
		}
	}
	return nil
}

func prefixErr(profile string, err error) error {
	lines := strings.Split(err.Error(), "\n")
	for i := range lines {
		lines[i] = profile + ": " + lines[i]
	}
	return errors.New(strings.Join(lines, "\n"))
}

// checkBounds enforces root values of bounded options as absolute limits, and
// that all profiles' warm runners fit within the root maxRunners.
func checkBounds(root *Config, r *Resolved) error {
	var errs []error
	sumMin := 0
	for _, p := range r.Profiles {
		sumMin += p.MinRunners
		if p.ID == DefaultProfile {
			continue
		}
		for _, o := range options {
			if o.bound == boundNone {
				continue
			}
			rv, ok1 := o.numeric(root)
			pv, ok2 := o.numeric(p.Config)
			if !ok1 || !ok2 {
				continue
			}
			switch {
			// ceilings where 0 = unlimited: a root 0 caps nothing, and a
			// profile 0 (unlimited) under a capped root exceeds it
			case o.bound == boundCeiling && o.zeroUnlimited && rv == 0:
			case o.bound == boundCeiling && o.zeroUnlimited && pv == 0 && rv > 0:
				errs = append(errs, fmt.Errorf("aux.%s.%s=0 (unlimited) exceeds the root %s=%s (a profile may only lower it)",
					p.ID, o.key, o.key, o.get(root)))
			case o.bound == boundCeiling && pv > rv:
				errs = append(errs, fmt.Errorf("aux.%s.%s=%s exceeds the root %s=%s (a profile may only lower it)",
					p.ID, o.key, o.get(p.Config), o.key, o.get(root)))
			case o.bound == boundFloor && pv < rv:
				errs = append(errs, fmt.Errorf("aux.%s.%s=%s is below the root %s=%s (a profile may only raise it)",
					p.ID, o.key, o.get(p.Config), o.key, o.get(root)))
			}
		}
	}
	if sumMin > r.GlobalMax {
		var parts []string
		for _, p := range r.Profiles {
			parts = append(parts, fmt.Sprintf("%s=%d", p.ID, p.MinRunners))
		}
		errs = append(errs, fmt.Errorf("warm runners of all profiles (%s, total %d) exceed the root maxRunners=%d",
			strings.Join(parts, " "), sumMin, r.GlobalMax))
	}
	return errors.Join(errs...)
}

// tenant identifies the GitHub owner a URL belongs to (host/org).
func tenant(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return strings.ToLower(raw)
	}
	segs := strings.Split(strings.Trim(u.Path, "/"), "/")
	t := strings.ToLower(u.Host) + "/" + strings.ToLower(segs[0])
	if segs[0] == "enterprises" && len(segs) > 1 {
		t += "/" + strings.ToLower(segs[1])
	}
	return t
}

// crossCheck enforces invariants between profiles.
func crossCheck(ps []Profile) error {
	var errs []error
	type setKey struct{ url, group, name string }
	sets := map[setKey]string{}
	caches := map[string]Profile{}
	prefixes := map[string]string{}
	for _, p := range ps {
		// Prefixes identify runners and their repo-volume slots; one must never be
		// a prefix of another or cleanup could match the other profile's runners.
		for pre, other := range prefixes {
			if strings.HasPrefix(pre, p.Run.NamePrefix) || strings.HasPrefix(p.Run.NamePrefix, pre) {
				errs = append(errs, fmt.Errorf("profiles %q and %q have overlapping runner.namePrefix %q / %q", other, p.ID, pre, p.Run.NamePrefix))
			}
		}
		prefixes[p.Run.NamePrefix] = p.ID
		k := setKey{strings.ToLower(strings.TrimRight(p.URL, "/")), strings.ToLower(p.RunnerGroup), strings.ToLower(p.Config.Name)}
		if other, ok := sets[k]; ok {
			errs = append(errs, fmt.Errorf("profiles %q and %q register the same scale set %q in %s (runner group %q); give one a different name, url or runnerGroup",
				other, p.ID, p.Config.Name, p.URL, p.RunnerGroup))
		}
		sets[k] = p.ID
		// The shared volume must never span GitHub owners. The repo volume is
		// keyed by <owner>/<repo>, so different owners never meet in it.
		if h := p.Volumes.Shared().HostPath; h != "" {
			path := filepath.Clean(h)
			if other, ok := caches[path]; ok && tenant(other.URL) != tenant(p.URL) {
				errs = append(errs, fmt.Errorf("profiles %q (%s) and %q (%s) share volumes.shared.hostPath %s; a shared volume must never span GitHub owners. "+
					"Set aux.%s.volumes.shared.hostPath to its own directory, or \"\" to disable",
					other.ID, tenant(other.URL), p.ID, tenant(p.URL), path, p.ID))
			}
			caches[path] = p
		}
	}
	return errors.Join(errs...)
}
