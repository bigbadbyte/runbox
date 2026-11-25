// Package runc is the direct OCI-runtime backend: each sandbox is a bundle
// (config.json plus a root filesystem) run detached by an OCI runtime binary,
// runc by default. No daemon is involved.
//
// The bundle lives on a private tmpfs under the temp directory. The root is
// either an unpacked image (Spec.RootFS.Dir) under a per-sandbox writable
// overlay, so the image is never changed, or an empty root with host system
// directories bound read-only. The process runs as root inside the container
// with every capability dropped, no_new_privs set and a seccomp filter
// (Config.Seccomp, default moby's profile: property syscall_filter); with Spec.UIDMap that
// root is an unprivileged uid on the host (a user namespace, property
// userns). With Config.UIDSlots every owner gets its own claimed host range
// as its map (property tenant_uid_isolation, RFC 056); without either there
// is no user namespace.
//
// Needs root. Teardown goes through safefs: nothing is ever deleted through
// a live mount (wisp incident 2026-10-29).
package runc

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/safefs"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/seccomp"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/uidslots"
)

// Name is the backend name.
const Name = "runc"

// FaultStage is the teardown fault stage the driver reports (safefs.Fault).
const FaultStage = "oci_before_unmount"

// Defaults for the Config fields.
const (
	DefaultRuntime      = "runc"
	DefaultPrefix       = "sandbox-oci-"
	DefaultIDPrefix     = "sandbox-"
	DefaultHostname     = "sandbox"
	DefaultCgroupParent = "/sandbox"
)

// KeepaliveArgs is the init process when Spec.Init is empty (exec mode): it
// only keeps the container alive so commands can be exec'd into it.
var KeepaliveArgs = []string{"/bin/sh", "-c", "while true; do sleep 2147483647; done"}

// DefaultHostBinds are the host directories bound read-only into a sandbox
// without an image root; those missing on the host are skipped.
var DefaultHostBinds = []string{"/bin", "/usr", "/lib", "/lib64", "/etc"}

// Config configures the backend. Zero values take the defaults above.
type Config struct {
	Runtime      string   // OCI runtime binary (runc, runsc, ...)
	TempDir      string   // where bundles are made; "" = os.TempDir()
	Prefix       string   // bundle directory name prefix; teardown refuses others
	IDPrefix     string   // container id = IDPrefix + Spec.Name
	Hostname     string   // container hostname
	CgroupParent string   // cgroups path = CgroupParent + "/" + id
	HostBinds    []string // nil = the existing DefaultHostBinds
	// Seccomp is the syscall filter, resolved for this host and no
	// capabilities; nil = seccomp.Default(). A profile that allows
	// everything drops property syscall_filter.
	Seccomp *seccomp.Profile
	// UIDSlots, if set, gives each tenant its own host uid/gid range and
	// its writable mount sources (property tenant_uid_isolation).
	UIDSlots *uidslots.Allocator
	// SlotKey names the tenant a spec belongs to; specs with the same key
	// share a uid slot. nil = Spec.Owner. A client that runs several
	// tenants under one owner keys by Owner and Name.
	SlotKey func(sandbox.Spec) string
	Logger  *slog.Logger
}

// Backend creates runc sandboxes.
type Backend struct {
	cfg    Config
	guard  safefs.Guard
	filter *seccomp.Linux
	props  sandbox.PropertySet

	mu   sync.Mutex
	live map[string]bool // container ids in use
}

var _ sandbox.Backend = (*Backend)(nil)

// stat is os.Stat; a variable so tests can simulate hosts without /lib64.
var stat = os.Stat

// New validates cfg and returns the backend.
func New(cfg Config) (*Backend, error) {
	cfg = withDefaults(cfg)
	var errs []error
	if !cleanAbs(cfg.TempDir) || cfg.TempDir == "/" {
		errs = append(errs, fmt.Errorf("temp dir %q must be an absolute, clean path other than /", cfg.TempDir))
	}
	for _, p := range []string{cfg.Prefix, cfg.IDPrefix} {
		if strings.ContainsAny(p, "/\x00") {
			errs = append(errs, fmt.Errorf("prefix %q must not contain /", p))
		}
	}
	if !cleanAbs(cfg.CgroupParent) {
		errs = append(errs, fmt.Errorf("cgroup parent %q must be an absolute, clean path", cfg.CgroupParent))
	}
	for _, hb := range cfg.HostBinds {
		if !cleanAbs(hb) || hb == "/" {
			errs = append(errs, fmt.Errorf("host bind %q must be an absolute, clean path other than /", hb))
		}
	}
	filter, err := seccomp.Resolve(*cfg.Seccomp, seccomp.HostEnv(nil))
	if err != nil {
		errs = append(errs, err)
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%w: runc: %w", sandbox.ErrInvalidSpec, err)
	}
	return &Backend{cfg: cfg, guard: safefs.Guard{Bases: []string{cfg.TempDir}, Prefix: cfg.Prefix}, filter: filter, props: properties(cfg),
		live: map[string]bool{}}, nil
}

func properties(cfg Config) sandbox.PropertySet {
	p := []sandbox.Property{sandbox.PropUserNS, sandbox.PropHostNetwork}
	if cfg.Seccomp.Restrictive() {
		p = append(p, sandbox.PropSyscallFilter)
	}
	if cfg.UIDSlots != nil {
		p = append(p, sandbox.PropTenantUIDIsolation)
	}
	return sandbox.NewSet(p...)
}

func withDefaults(c Config) Config {
	def := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	def(&c.Runtime, DefaultRuntime)
	def(&c.TempDir, os.TempDir())
	def(&c.Prefix, DefaultPrefix)
	def(&c.IDPrefix, DefaultIDPrefix)
	def(&c.Hostname, DefaultHostname)
	def(&c.CgroupParent, DefaultCgroupParent)
	if c.HostBinds == nil {
		c.HostBinds = existing(DefaultHostBinds)
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
	if c.Seccomp == nil {
		p := seccomp.Default()
		c.Seccomp = &p
	}
	return c
}

func existing(paths []string) []string {
	out := []string{}
	for _, p := range paths {
		if _, err := stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

func cleanAbs(p string) bool { return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p }

// Name implements sandbox.Backend.
func (b *Backend) Name() string { return Name }

// Properties implements sandbox.Backend.
func (b *Backend) Properties() sandbox.PropertySet { return b.props }

var features = sandbox.NewSet(
	sandbox.FeatureRootFSDir, sandbox.FeatureReadOnlyRoot, sandbox.FeatureInit,
	sandbox.FeatureMounts, sandbox.FeatureReadOnlyMounts, sandbox.FeatureNetworkHost, sandbox.FeatureNetworkNone,
	sandbox.FeatureLimitCPU, sandbox.FeatureLimitMemory, sandbox.FeatureLimitPids, sandbox.FeatureIDMap,
	sandbox.FeatureStdin, sandbox.FeatureStderr,
)

// Features implements sandbox.Backend. Exec files and labels are not
// supported.
func (b *Backend) Features() sandbox.FeatureSet { return features }

// lookPath and euid are seams for Preflight tests.
var (
	lookPath = exec.LookPath
	euid     = os.Geteuid
)

// Preflight implements sandbox.Backend: root, the runtime binary and, with
// uid slots, the block's reservation in /etc/subuid and /etc/subgid.
func (b *Backend) Preflight(context.Context) error {
	if euid() != 0 {
		return errors.New("runc backend needs root")
	}
	if _, err := lookPath(b.cfg.Runtime); err != nil {
		return fmt.Errorf("runtime %s: %w", b.cfg.Runtime, err)
	}
	if b.cfg.UIDSlots != nil {
		return b.cfg.UIDSlots.Check()
	}
	return nil
}

// Create implements sandbox.Backend: Provision, then Start.
func (b *Backend) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	c, err := b.Provision(s)
	if err != nil {
		return nil, err
	}
	if err := c.Start(ctx); err != nil {
		if rerr := c.Remove(ctx); rerr != nil {
			b.cfg.Logger.Warn("runc: cleanup after failed start", "id", c.id, "err", rerr)
		}
		return nil, err
	}
	return c, nil
}

// Provision checks s and builds its bundle (mounts, root, config.json)
// without starting the runtime. Remove undoes it.
func (b *Backend) Provision(s sandbox.Spec) (*Container, error) {
	if err := sandbox.CheckSpec(b, s); err != nil {
		return nil, err
	}
	if err := b.checkMounts(s); err != nil {
		return nil, err
	}
	s, err := b.tenantIDs(s)
	if err != nil {
		return nil, err
	}
	id := b.cfg.IDPrefix + s.Name
	if err := b.reserve(id); err != nil {
		return nil, err
	}
	c := newContainer(b, s, id)
	if err := c.provision(); err != nil {
		if terr := c.teardown(); terr != nil {
			b.cfg.Logger.Warn("runc: cleanup after failed provision", "id", id, "err", terr)
		}
		b.release(id)
		return nil, err
	}
	return c, nil
}

func (b *Backend) reserve(id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.live[id] {
		return fmt.Errorf("%w: sandbox %s already exists", sandbox.ErrInvalidSpec, id)
	}
	b.live[id] = true
	return nil
}

func (b *Backend) release(id string) {
	b.mu.Lock()
	delete(b.live, id)
	b.mu.Unlock()
}

// reservedTargets hold the container's pseudo-filesystems.
var reservedTargets = []string{"/proc", "/dev", "/sys"}

// checkMounts refuses spec mounts over the pseudo-filesystems, over the host
// binds of a root without an image, and of the host's /.
func (b *Backend) checkMounts(s sandbox.Spec) error {
	owned := reservedTargets
	if s.RootFS.Dir == "" {
		owned = append(append([]string{}, owned...), b.cfg.HostBinds...)
	}
	var errs []string
	for _, m := range s.Mounts {
		if m.Source == "/" {
			errs = append(errs, "mount source must not be /")
		}
		for _, o := range owned {
			if m.Target == o || strings.HasPrefix(m.Target, o+"/") {
				errs = append(errs, fmt.Sprintf("mount target %s is part of the container", m.Target))
			}
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %s", sandbox.ErrInvalidSpec, strings.Join(errs, "; "))
	}
	return nil
}
