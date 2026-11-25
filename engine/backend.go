package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// Labels on every container the driver makes. List and every change filter
// by them: the daemon is shared (gha-scaleset runs on it), so a container
// without the owner's labels is never touched.
const (
	LabelManaged = "io.bbb.sandbox.managed" // "true"
	LabelOwner   = "io.bbb.sandbox.owner"
	LabelName    = "io.bbb.sandbox.name"
	LabelBackend = "io.bbb.sandbox.backend"
	// LabelHolder names the creating process ("pid/start/pidns"); Adopt
	// records a new holder in a claim file (labels are fixed at create).
	LabelHolder = "io.bbb.sandbox.holder"
	// LabelUserPrefix prefixes Spec.Labels.
	LabelUserPrefix = "io.bbb.sandbox.label."
)

// Defaults for the Config fields.
const (
	DefaultPrefix   = "sandbox-"
	DefaultHostname = "sandbox"
)

// KeepaliveArgs is the init process when Spec.Init is empty (exec mode).
var KeepaliveArgs = []string{"/bin/sh", "-c", "while true; do sleep 2147483647; done"}

// Config configures one engine backend: what the backend package fixes
// (name, runtime, properties, checks) plus the deployment's Options.
type Config struct {
	Name       string              // backend name (sysbox, gvisor, kata)
	Runtime    string              // OCI runtime name registered in the engine
	Properties sandbox.PropertySet // isolation the runtime provides
	// Checks run at preflight before the engine is asked (e.g. /dev/kvm).
	Checks []func(context.Context) error
	Options
}

// Options are the deployment's settings, the same for every engine backend.
type Options struct {
	Engine   Engine
	Image    string // image every sandbox runs (Spec has no image yet)
	Prefix   string // container name = Prefix + owner + "." + Spec.Name
	Hostname string
	// StateDir holds the claim files of adopted containers; "" =
	// <os.TempDir()>/sandbox-engine-<Name>.
	StateDir string
}

// Backend is a sandbox.Backend over an Engine.
type Backend struct {
	cfg   Config
	feats sandbox.FeatureSet
}

var _ sandbox.Backend = (*Backend)(nil)

// baseFeatures are honoured by every engine backend. Host networking is
// added only with property host_network; image rootfs dirs, id maps (the
// runtime owns the user namespace) and exec files are not supported.
var baseFeatures = []sandbox.Feature{
	sandbox.FeatureReadOnlyRoot, sandbox.FeatureInit, sandbox.FeatureMounts, sandbox.FeatureReadOnlyMounts,
	sandbox.FeatureNetworkNone, sandbox.FeatureLimitCPU, sandbox.FeatureLimitMemory, sandbox.FeatureLimitPids,
	sandbox.FeatureLabels, sandbox.FeatureStdin, sandbox.FeatureStderr,
}

// New validates cfg and returns the backend.
func New(cfg Config) (*Backend, error) {
	if cfg.Prefix == "" {
		cfg.Prefix = DefaultPrefix
	}
	if cfg.Hostname == "" {
		cfg.Hostname = DefaultHostname
	}
	if cfg.StateDir == "" {
		cfg.StateDir = filepath.Join(os.TempDir(), "sandbox-engine-"+cfg.Name)
	}
	var errs []error
	for field, v := range map[string]string{"name": cfg.Name, "runtime": cfg.Runtime, "image": cfg.Image} {
		if strings.TrimSpace(v) == "" {
			errs = append(errs, fmt.Errorf("%s is required", field))
		}
	}
	if cfg.Engine == nil {
		errs = append(errs, errors.New("engine is required"))
	}
	if !filepath.IsAbs(cfg.StateDir) || filepath.Clean(cfg.StateDir) != cfg.StateDir {
		errs = append(errs, fmt.Errorf("state dir %q must be an absolute, clean path", cfg.StateDir))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%w: engine backend: %w", sandbox.ErrInvalidSpec, err)
	}
	feats := slices.Clone(baseFeatures)
	if cfg.Properties.Has(sandbox.PropHostNetwork) {
		feats = append(feats, sandbox.FeatureNetworkHost)
	}
	return &Backend{cfg: cfg, feats: sandbox.NewSet(feats...)}, nil
}

// Name implements sandbox.Backend.
func (b *Backend) Name() string { return b.cfg.Name }

// Properties implements sandbox.Backend.
func (b *Backend) Properties() sandbox.PropertySet { return b.cfg.Properties }

// Features implements sandbox.Backend.
func (b *Backend) Features() sandbox.FeatureSet { return b.feats }

// Preflight implements sandbox.Backend: the backend's own checks, the
// runtime registered in the engine, the image present or pullable.
func (b *Backend) Preflight(ctx context.Context) error {
	for _, check := range b.cfg.Checks {
		if err := check(ctx); err != nil {
			return fmt.Errorf("%s: %w", b.cfg.Name, err)
		}
	}
	have, err := b.cfg.Engine.Runtimes(ctx)
	if err != nil {
		return fmt.Errorf("%s: engine: %w", b.cfg.Name, err)
	}
	if !slices.Contains(have, b.cfg.Runtime) {
		slices.Sort(have)
		return fmt.Errorf("%s: runtime %q not registered in the engine (have: %s)", b.cfg.Name, b.cfg.Runtime, strings.Join(have, ", "))
	}
	if err := b.cfg.Engine.EnsureImage(ctx, b.cfg.Image); err != nil {
		return fmt.Errorf("%s: image %s: %w", b.cfg.Name, b.cfg.Image, err)
	}
	return nil
}

// Create implements sandbox.Backend: a running container with the owner's
// labels, under the backend's runtime.
func (b *Backend) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	if err := sandbox.CheckSpec(b, s); err != nil {
		return nil, err
	}
	c := b.container(s)
	if _, err := b.cfg.Engine.Run(ctx, c); err != nil {
		return nil, fmt.Errorf("%s: create %s: %w", b.cfg.Name, c.Name, err)
	}
	return b.handle(c.Name), nil
}

// container maps a spec onto the engine's container.
func (b *Backend) container(s sandbox.Spec) Container {
	init := s.Init
	if len(init) == 0 {
		init = KeepaliveArgs
	}
	return Container{
		Name: b.containerName(s.Owner, s.Name), Image: b.cfg.Image, Runtime: b.cfg.Runtime,
		Init: init, TinyInit: true, Env: s.Env, Hostname: b.cfg.Hostname,
		Labels: b.labels(s), Mounts: s.Mounts, Network: s.EffectiveNetwork(),
		Limits: s.Limits, ReadOnly: s.RootFS.ReadOnly,
	}
}

func (b *Backend) labels(s sandbox.Spec) map[string]string {
	l := map[string]string{
		LabelManaged: "true", LabelOwner: s.Owner, LabelName: s.Name,
		LabelBackend: b.cfg.Name, LabelHolder: selfHolder(),
	}
	for k, v := range s.Labels {
		l[LabelUserPrefix+k] = v
	}
	return l
}

// containerName is unique per owner and name on the daemon. Characters the
// engine refuses in names are replaced; the owner label stays exact.
func (b *Backend) containerName(owner, name string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, owner)
	return b.cfg.Prefix + safe + "." + name
}
