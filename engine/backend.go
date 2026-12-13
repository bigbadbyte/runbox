package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox"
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
	// Security is how far the runtime's default confinement is relaxed
	// (zero = not at all); fixed by the backend package.
	Security Security
	Options
}

// Security relaxes a container's confinement so nested workloads (an inner
// dockerd, bwrap) run without a user namespace. Every field is a grant.
type Security struct {
	CapAdd, CapDrop []string // capabilities on top of the engine's default set ("ALL" allowed)
	// Unconfined lifts seccomp, AppArmor and the /proc and /sys masks.
	Unconfined bool
	// Scratch are targets that get an anonymous engine volume (removed with
	// the container) unless a mount or named volume already covers them.
	Scratch []string
}

// Options are the deployment's settings, the same for every engine backend.
type Options struct {
	Engine   Engine
	Image    string // default image; Spec.Image overrides it per sandbox
	Prefix   string // container name = Prefix + owner + "." + Spec.Name
	Hostname string
	// StateDir holds the claim files of adopted containers; "" =
	// <os.TempDir()>/sandbox-engine-<Name>.
	StateDir string
	// ImageAuth pulls Image (only Image, never a Spec.Image) with
	// credentials; the Engine must be an AuthPuller then. Zero = anonymous.
	ImageAuth ImageAuth
	// PrivilegeGain lets processes in a sandbox gain privilege (setuid
	// binaries such as sudo) up to the sandbox's own root; the runtime's
	// confinement still holds. false = no-new-privileges.
	PrivilegeGain bool
	// KeepPrefix names kept state (Spec.Keep): image KeepPrefix/<owner>.<key>,
	// volumes KeepPrefix-<owner>.<key>-<name>; "" = DefaultKeepPrefix.
	KeepPrefix string
}

// Backend is a sandbox.Backend over an Engine.
type Backend struct {
	cfg   Config
	feats sandbox.FeatureSet
}

var _ sandbox.Backend = (*Backend)(nil)

// baseFeatures are honoured by every engine backend. Host networking is
// added only with property host_network; image rootfs dirs, id maps (the
// runtime owns the user namespace) and exec files are not supported. Named
// networks are engine networks the host operator made (the caller picks
// which; the engine adapter never creates one).
var baseFeatures = []sandbox.Feature{
	sandbox.FeatureReadOnlyRoot, sandbox.FeatureInit, sandbox.FeatureMounts, sandbox.FeatureReadOnlyMounts, sandbox.FeatureMountsReceive,
	sandbox.FeatureNetworkNone, sandbox.FeatureLimitCPU, sandbox.FeatureLimitMemory, sandbox.FeatureLimitPids,
	sandbox.FeatureLimitFloors, sandbox.FeatureLimitIO, sandbox.FeatureLimitParent, sandbox.FeatureTmpfs, sandbox.FeatureShm, sandbox.FeatureReadOnlyPaths,
	sandbox.FeatureLabels, sandbox.FeatureStdin, sandbox.FeatureStderr,
	sandbox.FeatureImage, sandbox.FeatureNetworkNamed, sandbox.FeatureDNS,
	sandbox.FeatureImageInit, sandbox.FeatureNetworkShare, sandbox.FeatureHosts,
}

// New validates cfg and returns the backend.
func New(cfg Config) (*Backend, error) {
	if cfg.Prefix == "" {
		cfg.Prefix = DefaultPrefix
	}
	if cfg.Hostname == "" {
		cfg.Hostname = DefaultHostname
	}
	if cfg.KeepPrefix == "" {
		cfg.KeepPrefix = DefaultKeepPrefix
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
	errs = append(errs, checkAuth(cfg))
	if !filepath.IsAbs(cfg.StateDir) || filepath.Clean(cfg.StateDir) != cfg.StateDir {
		errs = append(errs, fmt.Errorf("state dir %q must be an absolute, clean path", cfg.StateDir))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%w: engine backend: %w", sandbox.ErrInvalidSpec, err)
	}
	return &Backend{cfg: cfg, feats: features(cfg)}, nil
}

// features are baseFeatures plus what cfg's properties and engine allow.
func features(cfg Config) sandbox.FeatureSet {
	feats := slices.Clone(baseFeatures)
	if cfg.Properties.Has(sandbox.PropHostNetwork) {
		feats = append(feats, sandbox.FeatureNetworkHost)
	}
	if _, ok := cfg.Engine.(Keeper); ok {
		feats = append(feats, sandbox.FeatureKeep)
	}
	if _, ok := cfg.Engine.(AuthPuller); ok {
		feats = append(feats, sandbox.FeatureImageAuth)
	}
	return sandbox.NewSet(feats...)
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
	if err := b.ensureDefaultImage(ctx); err != nil {
		return fmt.Errorf("%s: image %s: %w", b.cfg.Name, b.cfg.Image, err)
	}
	return nil
}

// checkAuth: credentials come as a pair, and need an engine that pulls
// with them.
func checkAuth(cfg Config) error {
	a := cfg.ImageAuth
	if a == (ImageAuth{}) {
		return nil
	}
	if a.Username == "" || a.Password == "" {
		return errors.New("image auth needs both username and password")
	}
	if _, ok := cfg.Engine.(AuthPuller); cfg.Engine != nil && !ok {
		return errors.New("image auth: the engine cannot pull with credentials")
	}
	return nil
}

// ensureDefaultImage makes Image present, with ImageAuth if set.
func (b *Backend) ensureDefaultImage(ctx context.Context) error {
	if b.cfg.ImageAuth == (ImageAuth{}) {
		return b.cfg.Engine.EnsureImage(ctx, b.cfg.Image)
	}
	return b.cfg.Engine.(AuthPuller).EnsureImageAuth(ctx, b.cfg.Image, b.cfg.ImageAuth)
}

// Create implements sandbox.Backend: a running container with the owner's
// labels, under the backend's runtime. A per-sandbox image (Spec.Image) is
// made present first; the default image is Preflight's. A kept sandbox
// starts from its kept state when that fits (keepStart).
func (b *Backend) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	if err := sandbox.CheckSpec(b, s); err != nil {
		return nil, err
	}
	c := b.container(s)
	if err := b.ensureImage(ctx, c.Image, s.ImageAuth); err != nil {
		return nil, fmt.Errorf("%s: image %s: %w", b.cfg.Name, c.Image, err)
	}
	if s.Keep.Key != "" {
		if err := b.keepStart(ctx, &c, s.Owner, s.Keep); err != nil {
			return nil, fmt.Errorf("%s: keep %s: %w", b.cfg.Name, s.Keep.Key, err)
		}
	}
	if _, err := b.cfg.Engine.Run(ctx, c); err != nil {
		return nil, fmt.Errorf("%s: create %s: %w", b.cfg.Name, c.Name, err)
	}
	return b.handle(c.Name), nil
}

// ensureImage makes a per-sandbox image present, with the spec's
// credentials if it has them (FeatureImageAuth needs an AuthPuller); the
// default image is Preflight's.
func (b *Backend) ensureImage(ctx context.Context, ref string, a sandbox.RegistryAuth) error {
	if a.Set() {
		return b.cfg.Engine.(AuthPuller).EnsureImageAuth(ctx, ref, ImageAuth{Username: a.Username, Password: a.Password})
	}
	if ref == b.cfg.Image {
		return nil
	}
	return b.cfg.Engine.EnsureImage(ctx, ref)
}

// container maps a spec onto the engine's container.
func (b *Backend) container(s sandbox.Spec) Container {
	init := s.Init
	if len(init) == 0 && !s.ImageInit {
		init = KeepaliveArgs
	}
	c := Container{
		Name: b.containerName(s.Owner, s.Name), Image: b.image(s), Runtime: b.cfg.Runtime,
		Init: init, TinyInit: true, Env: s.Env, Hostname: b.cfg.Hostname,
		Labels: b.labels(s), Mounts: s.Mounts, Network: s.EffectiveNetwork(), DNS: s.DNS, Hosts: s.Hosts,
		Limits: s.Limits, FS: s.FS, ReadOnly: s.RootFS.ReadOnly, PrivilegeGain: b.cfg.PrivilegeGain,
		Security: b.cfg.Security,
	}
	if s.ShareNetwork != "" {
		// owner-scoped: a spec can only join its own owner's sandboxes
		c.Share, c.Network, c.Hostname = b.containerName(s.Owner, s.ShareNetwork), "", ""
	}
	return c
}

func (b *Backend) image(s sandbox.Spec) string {
	if s.Image != "" {
		return s.Image
	}
	return b.cfg.Image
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
