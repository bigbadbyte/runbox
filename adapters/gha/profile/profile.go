// Package profile names what a CI system's binary exposes to its users:
// metric namespace, env prefix, image labels, the phases file and runner
// name defaults (RFC 002, Design 1). GitHub is the only built-in; its values
// are gha-scaleset's, byte for byte.
package profile

import (
	"fmt"
	"regexp"
	"strings"
)

// Profile is one CI system's user-visible names.
type Profile struct {
	Binary        string // flag set and help name
	MetricNS      string // metric namespace
	EnvPrefix     string // <EnvPrefix><KEY> env names, ending in "_"
	LabelPrefix   string // image and network labels: <LabelPrefix>contract, ...managed
	PhasesFile    string // where the runner image writes its phase marks
	NamePrefix    string // runner names <NamePrefix><profile>-
	DefaultDriver string // the CI driver a pool uses by default
}

// GitHub is gha-scaleset's profile.
var GitHub = Profile{
	Binary:        "sandbox-adapter-gha",
	MetricNS:      "gha_scaleset",
	EnvPrefix:     "GHA_SCALESET_",
	LabelPrefix:   "io.bbb.gha-scaleset.",
	PhasesFile:    "/run/gha-phases",
	NamePrefix:    "gha-",
	DefaultDriver: "github",
}

var (
	reNS     = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	reEnv    = regexp.MustCompile(`^[A-Z][A-Z0-9_]*_$`)
	reLabel  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*\.$`)
	reName   = regexp.MustCompile(`^[a-z][a-z0-9-]*-$`)
	reBinary = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
)

// Validate reports the first field that is not usable as a name.
func (p Profile) Validate() error {
	checks := []struct {
		field, v string
		re       *regexp.Regexp
	}{
		{"Binary", p.Binary, reBinary}, {"MetricNS", p.MetricNS, reNS}, {"EnvPrefix", p.EnvPrefix, reEnv},
		{"LabelPrefix", p.LabelPrefix, reLabel}, {"NamePrefix", p.NamePrefix, reName},
		{"DefaultDriver", p.DefaultDriver, reBinary},
	}
	for _, c := range checks {
		if !c.re.MatchString(c.v) {
			return fmt.Errorf("profile %s %q: want %s", c.field, c.v, c.re)
		}
	}
	if !strings.HasPrefix(p.PhasesFile, "/") {
		return fmt.Errorf("profile PhasesFile %q: want an absolute path", p.PhasesFile)
	}
	return nil
}

// Label is <LabelPrefix><name>.
func (p Profile) Label(name string) string { return p.LabelPrefix + name }

// Env is <EnvPrefix><suffix>.
func (p Profile) Env(suffix string) string { return p.EnvPrefix + suffix }
