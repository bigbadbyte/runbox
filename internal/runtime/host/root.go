package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime/host/sandbox"
)

// Root is everything a host runner needs root for (rfc GHA-026 §4). The
// backend asks for it by runner name and image id only; the implementation
// builds every path itself under Dir. Two implementations: Local (the
// daemon is root) and the privilege helper's client (the daemon dropped to
// `user:`; the root parent runs Local on its behalf).
type Root interface {
	RootFS
	RootUnits
	ReadFile(runner, path string) ([]byte, error)
}

// RootFS: images and runner roots.
type RootFS interface {
	HasImage(id string) bool
	// UnpackImage reads a docker export tar from r into rootfs/<id>.
	UnpackImage(id string, r io.Reader) error
	// MakeDirs creates the runner's directory tree (before its holder
	// container, which binds the runner's Docker data dir).
	MakeDirs(runner string) error
	PrepareRoot(p Prepare) error
	CleanupRoot(runner string) error
}

// RootUnits: runner units.
type RootUnits interface {
	StartUnit(u UnitRequest) error
	StopUnit(unit string) error
	UnitActive(unit string) bool
}

// Prepare is one runner's root: overlay on rootfs/<ImageID>, files inside.
type Prepare struct {
	Runner, ImageID, Holder string
	ResolvConf, Hostname    string
	Spec                    sandbox.Spec // Root and bind sources are checked by Local
}

// UnitRequest starts a runner's unit.
type UnitRequest struct {
	Runner, Unit, Slice string
	NetPid              int
	Limits              runtime.ResourceLimits
}

// Local is Root in this process (needs root). Also what the privilege
// helper runs for an unprivileged daemon.
type Local struct {
	Sys  Sys
	Self string // this binary (the sandbox helper of every runner)
	// Allowed reports whether a host path may be bound into a runner (the
	// helper: the daemon's configured volumes and job slots); nil = any.
	Allowed func(path string) bool
	mu      sync.Mutex
}

func (l *Local) runner(name string) layout { return layout{runnerDir(name)} }

// HasImage: rootfs/<id> is completely unpacked.
func (l *Local) HasImage(id string) bool {
	_, err := os.Stat(filepath.Join(Dir, "rootfs", id, ".complete"))
	return err == nil
}

// UnpackImage unpacks into rootfs/<id> (via .tmp) and prunes unused ones.
func (l *Local) UnpackImage(id string, r io.Reader) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.HasImage(id) {
		_, _ = io.Copy(io.Discard, r)
		return nil
	}
	dir := filepath.Join(Dir, "rootfs", id)
	if err := unpackFrom(r, dir); err != nil {
		return err
	}
	pruneRootfs(dir, keepRootfs)
	return nil
}

// MakeDirs creates the runner's directory tree.
func (l *Local) MakeDirs(runner string) error { return prepareDirs(l.runner(runner)) }

// PrepareRoot mounts the runner's overlay root (dirs from MakeDirs) and
// writes the files the sandbox needs.
func (l *Local) PrepareRoot(p Prepare) error {
	ly := l.runner(p.Runner)
	lower := filepath.Join(Dir, "rootfs", p.ImageID)
	if !l.HasImage(p.ImageID) {
		return fmt.Errorf("image %s is not unpacked", p.ImageID)
	}
	if err := l.checkSpec(ly, p.Spec); err != nil {
		return err
	}
	if err := prepareDirs(ly); err != nil {
		return err
	}
	if err := l.Sys.MountOverlay(lower, ly.upper(), ly.work(), ly.merged()); err != nil {
		return err
	}
	b, _ := json.Marshal(p.Spec)
	for path, data := range map[string][]byte{
		filepath.Join(ly.dir, "holder"): []byte(p.Holder + "\n"), filepath.Join(ly.dir, "lower"): []byte(lower + "\n"),
		ly.spec(): b,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return err
		}
	}
	if p.ResolvConf != "" {
		_ = os.WriteFile(filepath.Join(ly.merged(), "etc", "resolv.conf"), []byte(p.ResolvConf), 0o644)
	}
	return os.WriteFile(filepath.Join(ly.merged(), "etc", "hostname"), []byte(p.Hostname+"\n"), 0o644)
}

// checkSpec: the spec's root is this runner's merged dir, its binds are
// the runner's own docker dir or allowed host paths, and it is a valid
// sandbox plan.
func (l *Local) checkSpec(ly layout, s sandbox.Spec) error {
	if s.Root != ly.merged() {
		return fmt.Errorf("sandbox root %q is not the runner's", s.Root)
	}
	for _, b := range s.Binds {
		if b.Source != ly.docker() && l.Allowed != nil && !l.Allowed(b.Source) {
			return fmt.Errorf("sandbox bind %s: not a configured volume or job slot", b.Source)
		}
	}
	_, err := sandbox.Plan(s)
	return err
}

// prepareDirs: Dir and runners/ traversable, the overlay root listable.
func prepareDirs(ly layout) error {
	for _, d := range []string{Dir, filepath.Dir(ly.dir), ly.dir} {
		if err := os.MkdirAll(d, 0o711); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o711)
	}
	for d, mode := range map[string]os.FileMode{ly.upper(): 0o755, ly.work(): 0o700, ly.merged(): 0o755, ly.docker(): 0o710} {
		if err := os.MkdirAll(d, mode); err != nil {
			return err
		}
		if err := os.Chmod(d, mode); err != nil {
			return err
		}
	}
	return nil
}

// CleanupRoot unmounts and deletes the runner's directory.
func (l *Local) CleanupRoot(runner string) error {
	ly := l.runner(runner)
	if err := l.Sys.Unmount(ly.merged()); err != nil {
		return fmt.Errorf("unmount %s: %w", ly.merged(), err)
	}
	if !strings.HasPrefix(ly.dir, filepath.Join(Dir, "runners")+"/") {
		return errors.New("refusing to delete " + ly.dir)
	}
	return os.RemoveAll(ly.dir)
}

// StartUnit starts the runner's unit with this binary as sandbox helper.
func (l *Local) StartUnit(u UnitRequest) error {
	_, err := l.Sys.StartUnit(Unit{Name: u.Unit, Slice: u.Slice, NetPid: u.NetPid,
		Argv: []string{l.Self, HelperArg, l.runner(u.Runner).spec()}, Limits: u.Limits})
	return err
}

// StopUnit stops a runner's unit.
func (l *Local) StopUnit(unit string) error { return l.Sys.StopUnit(unit) }

// UnitActive reports whether a runner's unit runs.
func (l *Local) UnitActive(unit string) bool { return l.Sys.UnitActive(unit) }

// ReadFile reads a file inside the runner's root (never outside it).
func (l *Local) ReadFile(runner, path string) ([]byte, error) {
	ly := l.runner(runner)
	return os.ReadFile(filepath.Join(ly.merged(), filepath.Clean("/"+path)))
}

var _ Root = (*Local)(nil)
