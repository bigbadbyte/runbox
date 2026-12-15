// Package hostrun is the host-process backend (ported from gha-scaleset's
// runtime "host", its rfc GHA-017 and GHA-026): the sandbox is a process
// tree on the host, not a container. Each sandbox gets
//
//   - a root: an overlay of its image's root filesystem (unpacked once per
//     image id, read-only lower) and its own upper layer, so rm -rf / or
//     apt-get remove only touch its copy;
//   - a network: the namespace of a tiny "holder" container on the engine
//     network (the engine's IPAM, firewall, DNS and labels; also what
//     List and Adopt see);
//   - a systemd unit under Limits.Parent with the limits and a closed
//     device policy (no block devices);
//   - fresh mount, pid, uts, ipc and cgroup namespaces, built by the
//     helper (the frontend's own binary calling Helper), which pivots into
//     the root (rootplan) and execs the init process;
//   - optionally a user namespace (Config.Userns): root inside is an
//     unprivileged uid range on the host, one range per sandbox.
//
// Without a user namespace it protects the host from accidents, not from a
// sandbox escaping on purpose (it may use SYS_ADMIN): trusted work only.
// Agent mode only: no Exec. Root operations go through Root (Local in a
// root process, or the frontend's privileged helper).
package hostrun

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/engine"
)

// Name is the backend name.
const Name = "hostrun"

// Defaults for the Config fields.
const (
	DefaultHolderRuntime = "runc"
	DefaultUnitPrefix    = "sandbox-host-"
)

// HolderInit is the holder container's process.
var HolderInit = []string{"/bin/sleep", "infinity"}

// Config configures the backend.
type Config struct {
	// Engine runs the holders and exports images: it must be an
	// engine.ImageExporter and an engine.Pider, and an engine.Networker
	// with Userns. An engine.FileReader gives the holder's resolv.conf.
	Engine engine.Engine
	Root   Root
	// Dir is Root's directory (Local.Dir; the helper's for any other
	// Root); "" = Local's, else DefaultDir.
	Dir string
	Sys Sys // checks at Preflight; nil = HostSys
	// Checks run at Preflight first (e.g. the subuid block, uidslots).
	Checks        []func(context.Context) error
	Image         string // default image; Spec.Image overrides it
	ImageAuth     engine.ImageAuth
	Prefix        string // holder name = Prefix + owner + "." + Spec.Name; "" = engine.DefaultPrefix
	HolderRuntime string // OCI runtime of the holders; "" = DefaultHolderRuntime
	UnitPrefix    string // unit = UnitPrefix + holder id[:12]; "" = DefaultUnitPrefix
	// StateDir holds the claim files of adopted sandboxes; "" =
	// <os.TempDir()>/sandbox-hostrun.
	StateDir string
	RunMB    int64 // size of the sandbox's /run (MiB, 0 = unbounded)
	// Userns: sandboxes run in a user namespace. Must match Root (Local:
	// Slots set), which decides on its own side.
	Userns bool
	// HostDNS are the host's upstream resolvers, used when a sandbox has
	// no DNS list and its holder's resolv.conf can't be read; nil = none.
	HostDNS func() []netip.Addr
}

// Backend is the host-process sandbox.Backend.
type Backend struct {
	cfg   Config
	feats sandbox.FeatureSet
	props sandbox.PropertySet
	mu    sync.Mutex // one image unpack at a time
}

var _ sandbox.Backend = (*Backend)(nil)

// features: no exec (agent mode only), no host network, read-only root,
// id maps, IO throttles or exec files.
var features = []sandbox.Feature{
	sandbox.FeatureImage, sandbox.FeatureInit, sandbox.FeatureMounts, sandbox.FeatureReadOnlyMounts,
	sandbox.FeatureMountsReceive, sandbox.FeatureNetworkNone, sandbox.FeatureNetworkNamed, sandbox.FeatureDNS,
	sandbox.FeatureLimitCPU, sandbox.FeatureLimitMemory, sandbox.FeatureLimitPids, sandbox.FeatureLimitFloors,
	sandbox.FeatureLimitParent, sandbox.FeatureTmpfs, sandbox.FeatureShm, sandbox.FeatureReadOnlyPaths,
	sandbox.FeatureLabels, sandbox.FeatureKeep,
}

// New validates cfg and returns the backend.
func New(cfg Config) (*Backend, error) {
	cfg = withDefaults(cfg)
	if err := validate(cfg); err != nil {
		return nil, fmt.Errorf("%w: hostrun: %w", sandbox.ErrInvalidSpec, err)
	}
	props := sandbox.NewSet(sandbox.PropNestedDocker, sandbox.PropNestedNamespaces)
	if cfg.Userns {
		props = props.Union(sandbox.NewSet(sandbox.PropUserNS))
	}
	return &Backend{cfg: cfg, feats: sandbox.NewSet(features...), props: props}, nil
}

func withDefaults(cfg Config) Config {
	if cfg.Prefix == "" {
		cfg.Prefix = engine.DefaultPrefix
	}
	if cfg.HolderRuntime == "" {
		cfg.HolderRuntime = DefaultHolderRuntime
	}
	if cfg.UnitPrefix == "" {
		cfg.UnitPrefix = DefaultUnitPrefix
	}
	if cfg.StateDir == "" {
		cfg.StateDir = filepath.Join(os.TempDir(), "sandbox-"+Name)
	}
	if cfg.Sys == nil {
		cfg.Sys = HostSys{}
	}
	return cfg
}

func validate(cfg Config) error {
	var errs []error
	if strings.TrimSpace(cfg.Image) == "" {
		errs = append(errs, errors.New("image is required"))
	}
	if cfg.Root == nil {
		errs = append(errs, errors.New("root is required"))
	}
	if cfg.Engine == nil {
		return errors.Join(append(errs, errors.New("engine is required"))...)
	}
	if _, ok := cfg.Engine.(engine.ImageExporter); !ok {
		errs = append(errs, errors.New("the engine cannot export images"))
	}
	if _, ok := cfg.Engine.(engine.Pider); !ok {
		errs = append(errs, errors.New("the engine cannot tell a holder's pid"))
	}
	if _, ok := cfg.Engine.(engine.Networker); cfg.Userns && !ok {
		errs = append(errs, errors.New("userns: the engine cannot tell a holder's network"))
	}
	if a := cfg.ImageAuth; a != (engine.ImageAuth{}) {
		if _, ok := cfg.Engine.(engine.AuthPuller); !ok || a.Username == "" || a.Password == "" {
			errs = append(errs, errors.New("image auth needs username, password and an engine that pulls with them"))
		}
	}
	if !filepath.IsAbs(cfg.StateDir) || filepath.Clean(cfg.StateDir) != cfg.StateDir {
		errs = append(errs, fmt.Errorf("state dir %q must be an absolute, clean path", cfg.StateDir))
	}
	return errors.Join(errs...)
}

// Name implements sandbox.Backend.
func (b *Backend) Name() string { return Name }

// Properties implements sandbox.Backend: nested Docker and namespaces;
// userns with Config.Userns.
func (b *Backend) Properties() sandbox.PropertySet { return b.props }

// Features implements sandbox.Backend.
func (b *Backend) Features() sandbox.FeatureSet { return b.feats }

// geteuid is a seam for the root check.
var geteuid = os.Geteuid

// Preflight implements sandbox.Backend: the checks, root (with Local),
// systemd and overlayfs, the holder runtime, the default image present
// and unpacked (now, so the first sandbox doesn't wait for it).
func (b *Backend) Preflight(ctx context.Context) error {
	if err := b.AdoptPreflight(ctx); err != nil {
		return err
	}
	if err := b.ensureImage(ctx, b.cfg.Image); err != nil {
		return fmt.Errorf("%s: image %s: %w", Name, b.cfg.Image, err)
	}
	if _, err := b.rootfs(ctx, b.cfg.Image); err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	return nil
}

// AdoptPreflight implements sandbox.AdoptPreflighter: Preflight without
// the image (pulling and unpacking a runner image takes minutes and is
// only needed to create).
func (b *Backend) AdoptPreflight(ctx context.Context) error {
	for _, check := range b.cfg.Checks {
		if err := check(ctx); err != nil {
			return fmt.Errorf("%s: %w", Name, err)
		}
	}
	if _, local := b.cfg.Root.(*Local); local && geteuid() != 0 {
		return fmt.Errorf("%s: sandbox starts need root (or a privileged helper as Root)", Name)
	}
	if err := b.cfg.Sys.Check(); err != nil {
		return fmt.Errorf("%s: %w", Name, err)
	}
	have, err := b.cfg.Engine.Runtimes(ctx)
	if err != nil {
		return fmt.Errorf("%s: engine: %w", Name, err)
	}
	if !slices.Contains(have, b.cfg.HolderRuntime) {
		return fmt.Errorf("%s: holder runtime %q not registered in the engine", Name, b.cfg.HolderRuntime)
	}
	return nil
}

// ensureImage makes ref present (the default image with ImageAuth).
func (b *Backend) ensureImage(ctx context.Context, ref string) error {
	if ref != b.cfg.Image || b.cfg.ImageAuth == (engine.ImageAuth{}) {
		return b.cfg.Engine.EnsureImage(ctx, ref)
	}
	return b.cfg.Engine.(engine.AuthPuller).EnsureImageAuth(ctx, ref, b.cfg.ImageAuth)
}

// Reset drops owner's kept state of k (the next sandbox with k starts
// fresh).
func (b *Backend) Reset(_ context.Context, owner string, k sandbox.Keep) error {
	s := sandbox.Spec{Owner: owner, Name: "reset", Keep: k}
	if err := s.Validate(); err != nil {
		return err
	}
	return b.cfg.Root.StickyReset(StickyKey(owner, k.Key))
}
