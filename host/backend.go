// Package host is the jail backend: each sandbox is a directory holding
// read-only binds of host system directories (or of a curated toolbox
// tree), and each process runs in it under fresh mount and PID namespaces
// (and, unless network "host" is asked for, a loopback-only network
// namespace) after pivot_root.
//
// The jail is NOT a tenant boundary: processes run as host root without a
// user namespace or syscall filter. Its properties say so (RFC 056): it
// provides only nested_namespaces and host_network.
//
// Needs root. Teardown goes through safefs: nothing is ever deleted
// through a live mount (wisp incident 2026-10-29).
package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/safefs"
)

// Name is the backend name.
const Name = "jail"

// DefaultPrefix names jail directories unless Config.Prefix is set.
const DefaultPrefix = "sandbox-jail-"

// FaultStage is the teardown fault stage the jail reports (safefs.Fault).
const FaultStage = "before_unmount"

// Config configures the jail backend.
type Config struct {
	// Binds are the read-only rootfs binds; nil = DefaultBinds. Build them
	// with ResolveBinds from configuration.
	Binds []Bind
	// TempDir is where jail directories are made; "" = os.TempDir().
	TempDir string
	// Prefix starts every jail directory name; "" = DefaultPrefix. Teardown
	// refuses to remove anything not named so.
	Prefix string
	// Logger receives non-fatal problems; nil = slog.Default().
	Logger *slog.Logger
}

// Backend creates jails.
type Backend struct {
	binds  []Bind
	tmp    string
	prefix string
	log    *slog.Logger
	guard  safefs.Guard
	launch launcher
}

var _ sandbox.Backend = (*Backend)(nil)

// New validates cfg and returns the backend. Invalid binds are an error;
// a caller must then refuse to run rather than fall back to anything else.
func New(cfg Config) (*Backend, error) {
	b := &Backend{binds: cfg.Binds, tmp: cfg.TempDir, prefix: cfg.Prefix, log: cfg.Logger, launch: unshareLauncher}
	if b.binds == nil {
		b.binds = DefaultBinds()
	}
	if b.tmp == "" {
		b.tmp = os.TempDir()
	}
	if b.prefix == "" {
		b.prefix = DefaultPrefix
	}
	if b.log == nil {
		b.log = slog.Default()
	}
	var errs []error
	for _, bind := range b.binds {
		errs = append(errs, checkBind(bind))
	}
	if !filepath.IsAbs(b.tmp) || filepath.Clean(b.tmp) != b.tmp || b.tmp == "/" {
		errs = append(errs, fmt.Errorf("temp dir %q must be an absolute, clean path other than /", b.tmp))
	}
	if strings.ContainsAny(b.prefix, "/\x00") {
		errs = append(errs, fmt.Errorf("prefix %q must not contain /", b.prefix))
	}
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%w: jail: %w", sandbox.ErrInvalidSpec, err)
	}
	b.guard = safefs.Guard{Bases: []string{b.tmp}, Prefix: b.prefix}
	return b, nil
}

// Name implements sandbox.Backend.
func (b *Backend) Name() string { return Name }

// Properties implements sandbox.Backend: no user namespace, no syscall
// filter, the host kernel — only nested namespaces and host networking.
func (b *Backend) Properties() sandbox.PropertySet {
	return sandbox.NewSet(sandbox.PropNestedNamespaces, sandbox.PropHostNetwork)
}

var features = sandbox.NewSet(
	sandbox.FeatureNetworkNone, sandbox.FeatureNetworkHost,
	sandbox.FeatureMounts, sandbox.FeatureReadOnlyMounts, sandbox.FeatureExecFiles,
)

// Features implements sandbox.Backend. Output is one merged stream (no
// FeatureStderr) and processes get no stdin.
func (b *Backend) Features() sandbox.FeatureSet { return features }

// lookPath and euid are seams for Preflight tests.
var (
	lookPath = exec.LookPath
	euid     = os.Geteuid
)

// Preflight implements sandbox.Backend: the jail needs root and unshare.
func (b *Backend) Preflight(context.Context) error {
	if euid() != 0 {
		return errors.New("jail needs root")
	}
	if _, err := lookPath("unshare"); err != nil {
		return fmt.Errorf("jail needs unshare: %w", err)
	}
	return nil
}

// Create implements sandbox.Backend: it builds and mounts the jail.
func (b *Backend) Create(_ context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	if err := sandbox.CheckSpec(b, s); err != nil {
		return nil, err
	}
	if err := b.checkMounts(s.Mounts); err != nil {
		return nil, err
	}
	dir, err := CreateDir(b.tmp, b.prefix)
	if err != nil {
		return nil, fmt.Errorf("create jail dir: %w", err)
	}
	sb := newJail(b, s, dir)
	if err := sb.writeOwner(); err != nil {
		_ = sb.teardown()
		return nil, err
	}
	if err := layout(dir, b.binds, s.Mounts); err != nil {
		_ = sb.teardown()
		return nil, err
	}
	if err := sb.m.setup(b.binds, s.Mounts); err != nil {
		_ = sb.teardown()
		return nil, err
	}
	return sb, nil
}

// jailOwned are jail paths a spec mount may not cover or sit under.
var jailOwned = []string{"/proc", "/dev", "/.old_root", "/tmp/.entry", "/bin", "/usr", "/lib", "/lib64", "/etc"}

// checkMounts refuses spec mounts over the jail's own structure, sources
// that are / or hold the jail base (teardown would walk into itself).
func (b *Backend) checkMounts(ms []sandbox.Mount) error {
	tmp := filepath.Clean(b.tmp)
	var errs []string
	for _, m := range ms {
		for _, own := range jailOwned {
			if m.Target == own || strings.HasPrefix(m.Target, own+"/") {
				errs = append(errs, fmt.Sprintf("mount target %s is part of the jail", m.Target))
			}
		}
		if m.Source == "/" || m.Source == tmp || strings.HasPrefix(tmp+"/", m.Source+"/") {
			errs = append(errs, fmt.Sprintf("mount source %s contains the jail base %s", m.Source, tmp))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %s", sandbox.ErrInvalidSpec, strings.Join(errs, "; "))
	}
	return nil
}
