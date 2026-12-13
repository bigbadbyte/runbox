package hub

import (
	"context"
	"fmt"
	"path"
	"slices"
	"strconv"
	"time"

	"github.com/bigbadbyte/runbox"
)

// Profile is one kind of sandbox the host offers. It is host
// configuration: frontends pick a profile by name and may override only
// what Overridable allows, within its bounds (GHA-023 §10).
type Profile struct {
	// Require is the isolation requirement (RFC 056 presets/properties).
	Require sandbox.PropertySet
	// Backends is the allow-list in preference order; Select picks the
	// first registered one that meets Require. Never downgrades.
	Backends []string
	// Adopts are further backends whose running sandboxes of this profile
	// Adopt keeps (made before the profile moved to another backend); new
	// sandboxes never go there.
	Adopts []string
	// Mode is the default when a job omits it (ModeAgent | ModeExec).
	Mode string
	// Image is the default image. It becomes Spec.Image; on a backend
	// without FeatureImage the Prepare hook must turn it into a rootfs (and
	// clear Spec.Image), or the create fails naming the feature.
	Image string
	// Resources are the defaults; zero fields mean unlimited.
	Resources Resources
	// Priority is the default admission priority.
	Priority int
	// Idle and Max are the default lifetimes; 0 = none.
	Idle, Max time.Duration
	// Network, DNS, RootFS, Mounts, UIDMap and GIDMap go into every Spec.
	// Network may name an engine network the host operator made.
	Network sandbox.Network
	DNS     []string
	RootFS  sandbox.RootFS
	Mounts  []sandbox.Mount
	// Volumes are host directories a job may bind-mount by name
	// (start.mounts); a job never names a host path itself.
	Volumes map[string]HostVolume
	UIDMap  []sandbox.IDMapping
	GIDMap  []sandbox.IDMapping
	// MaxSandboxes caps the profile's sandboxes across clients; 0 = no cap.
	MaxSandboxes int
	// EvictLRU: when a quota is full, remove the client's least recently
	// used idle sandbox of this profile instead of refusing (wisp's warm
	// pool). An evicted event is sent.
	EvictLRU bool
	// Overridable lists the fields a job may set and their bounds.
	Overridable Overrides
	// StopGrace, if set, replaces Config.StopGrace for this profile's
	// sandboxes.
	StopGrace time.Duration
	// Prepare, if set, finishes the Spec for one sandbox (frontend-specific
	// mounts, image → rootfs). An error fails the Create.
	Prepare func(ctx context.Context, r Resolved, s *sandbox.Spec) error
}

// HostVolume is a host directory (absolute, clean) the profile offers;
// ReadOnly forces every mount of it read-only.
type HostVolume struct {
	Path     string
	ReadOnly bool
}

// Overrides is GHA-023 §10's `overridable` block. A field not listed can't
// be overridden. A value outside the bounds is rejected, never clamped.
type Overrides struct {
	// Fields maps an override key (see OverrideKeys) to its bound.
	Fields map[string]Bound
	// When, if set, allows overrides only for jobs whose trusted job facts
	// match.
	When *When
}

// Bound limits one overridable field. Max is a number (resources,
// priority) or a duration (lifetimes); Allow lists permitted values (image,
// runtime), volume kinds, or label keys.
type Bound struct {
	Max   string
	Allow []string
}

// When matches trusted job facts (Job.Job). Nil fields match anything.
type When struct {
	ProtectedRef *bool
	Fork         *bool
	Events       []string
}

// The override keys and what kind of bound each takes.
const (
	keyCPUs     = "resources.cpus"
	keyMemoryMB = "resources.memoryMB"
	keyPids     = "resources.pids"
	keyPriority = "priority"
	keyIdle     = "lifetime.idle"
	keyMax      = "lifetime.max"
	keyImage    = "image"
	keyRuntime  = "runtime"
	keyVolumes  = "volumes"
	keyLabels   = "metrics.labels"
)

type boundKind int

const (
	boundNumber boundKind = iota
	boundDuration
	boundAllow
)

var overrideKeys = map[string]boundKind{
	keyCPUs: boundNumber, keyMemoryMB: boundNumber, keyPids: boundNumber, keyPriority: boundNumber,
	keyIdle: boundDuration, keyMax: boundDuration,
	keyImage: boundAllow, keyRuntime: boundAllow, keyVolumes: boundAllow, keyLabels: boundAllow,
}

// OverrideKeys lists the keys Overrides.Fields accepts, sorted.
func OverrideKeys() []string {
	keys := make([]string, 0, len(overrideKeys))
	for k := range overrideKeys {
		keys = append(keys, k)
	}
	return sandbox.NewSet(keys...).Items()
}

// Client is one frontend. Its owner is fixed here, never chosen by the
// frontend, so a client only ever sees its own sandboxes.
type Client struct {
	Owner string
	// Profiles the client may use.
	Profiles []string
	// MaxSandboxes caps the client's sandboxes; 0 = no cap.
	MaxSandboxes int
}

// check validates a profile's configuration (every problem listed).
func (p Profile) check(name string, reg *sandbox.Registry, v *violations) {
	if !validPart(name) {
		v.add("profile %q: name must be 1-32 chars of [A-Za-z0-9_-]", name)
	}
	if p.Mode != "" && p.Mode != ModeAgent && p.Mode != ModeExec {
		v.add("profile %q: mode %q (%s | %s)", name, p.Mode, ModeAgent, ModeExec)
	}
	if len(p.Backends) == 0 {
		v.add("profile %q: backends: at least one required", name)
	}
	for _, b := range append(slices.Clone(p.Backends), p.Adopts...) {
		if _, ok := reg.Get(b); !ok {
			v.add("profile %q: backend %q is not registered", name, b)
		}
	}
	p.Overridable.check(name, p.Backends, v)
	for _, n := range sortedKeys(p.Volumes) {
		if hp := p.Volumes[n].Path; !validName(n) || !cleanHostPath(hp) {
			v.add("profile %q: volume %q -> %q needs a name of [A-Za-z0-9_-] and an absolute, clean host path", name, n, hp)
		}
	}
}

func cleanHostPath(p string) bool { return path.IsAbs(p) && path.Clean(p) == p && p != "/" }

func (o Overrides) check(profile string, backends []string, v *violations) {
	allowed := sandbox.NewSet(backends...)
	for key, b := range o.Fields {
		kind, ok := overrideKeys[key]
		if !ok {
			v.add("profile %q: overridable %q is not a known key %v", profile, key, OverrideKeys())
			continue
		}
		if err := b.check(kind); err != nil {
			v.add("profile %q: overridable %q: %v", profile, key, err)
		}
		if key == keyRuntime {
			for _, r := range b.Allow {
				if !allowed.Has(r) {
					v.add("profile %q: overridable runtime %q is not in the profile's backends", profile, r)
				}
			}
		}
	}
}

func (b Bound) check(kind boundKind) error {
	switch kind {
	case boundNumber:
		if _, err := strconv.ParseFloat(b.Max, 64); err != nil {
			return fmt.Errorf("max %q must be a number", b.Max)
		}
	case boundDuration:
		if _, err := time.ParseDuration(b.Max); err != nil {
			return fmt.Errorf("max %q must be a duration", b.Max)
		}
	default:
		if len(b.Allow) == 0 {
			return fmt.Errorf("allow: at least one value required")
		}
	}
	return nil
}

// matches reports whether the job facts satisfy w.
func (w *When) matches(j JobPart) bool {
	if w == nil {
		return true
	}
	if w.ProtectedRef != nil && *w.ProtectedRef != j.ProtectedRef {
		return false
	}
	if w.Fork != nil && *w.Fork != j.Fork {
		return false
	}
	return len(w.Events) == 0 || sandbox.NewSet(w.Events...).Has(j.Event)
}

func (p Profile) mode() string {
	if p.Mode == "" {
		return ModeExec
	}
	return p.Mode
}
