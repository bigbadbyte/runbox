package hostrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	sbx "github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/uidslots"
)

// Sys is the host side: mounts and units (root, Linux). HostSys in
// production, a fake in tests.
type Sys interface {
	MountOverlay(lower, upper, work, target string) error
	Unmount(target string) error
	// StartUnit starts u as a transient systemd service (resource limits,
	// closed device policy).
	StartUnit(u Unit) error
	// StopUnit stops the unit and waits until its processes are gone.
	StopUnit(name string) error
	UnitActive(name string) bool
	// Check verifies the host can run host sandboxes (systemd, overlayfs,
	// cgroup v2).
	Check() error
}

// Unit is one sandbox's transient systemd service.
type Unit struct {
	Name   string // without .service
	Slice  string // "" = system.slice
	NetPid int
	Argv   []string
	Limits UnitLimits
}

// Local is Root in this process (needs root). Also what a frontend's
// privileged helper runs for an unprivileged main process.
type Local struct {
	Sys Sys
	Dir string // DefaultDir when ""
	// Helper is the argv prefix of every sandbox's unit; the spec path is
	// appended (e.g. [self, "host-runner-sandbox"]). The binary must call
	// Helper with the remaining args.
	Helper []string
	// Allowed reports whether a host path may be bound into a sandbox
	// (besides its own Docker dir); nil = any.
	Allowed func(path string) bool
	// Slots: sandboxes run in a user namespace, each in a range claimed
	// here (the root side's choice, never the request's); nil = none.
	Slots *uidslots.Allocator
	mu    sync.Mutex
}

var _ Root = (*Local)(nil)

func (l *Local) layout() layout {
	if l.Dir == "" {
		return layout{DefaultDir}
	}
	return layout{l.Dir}
}

// HasImage: rootfs/<id> is completely unpacked.
func (l *Local) HasImage(id string) bool { return Unpacked(l.Dir, id) }

// Unpacked reports whether image id is completely unpacked under dir
// (DefaultDir when ""). The directories are traversable for everyone, so
// an unprivileged frontend can tell without its helper.
func Unpacked(dir, id string) bool {
	if dir == "" {
		dir = DefaultDir
	}
	if !validImageID(id) {
		return false
	}
	_, err := os.Stat(filepath.Join(layout{dir}.rootfs(id), completeMarker))
	return err == nil
}

// ValidImageID: 64 lowercase hex digits (an engine image id without its
// "sha256:").
func ValidImageID(id string) bool { return validImageID(id) }

// UnpackImage unpacks into rootfs/<id> (via .tmp) and prunes unused ones.
func (l *Local) UnpackImage(id string, r io.Reader) error {
	if !validImageID(id) {
		return fmt.Errorf("image id %q", id)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.HasImage(id) {
		_, _ = io.Copy(io.Discard, r)
		return nil
	}
	ly := l.layout()
	if err := traversable(ly.dir, filepath.Dir(ly.rootfs(id))); err != nil {
		return err
	}
	if err := unpackFrom(r, ly.rootfs(id)); err != nil {
		return err
	}
	pruneRootfs(ly, ly.rootfs(id), keepRootfs)
	return nil
}

// validImageID: 64 lowercase hex digits (a sha256 without its prefix).
func validImageID(id string) bool {
	return len(id) == 64 && strings.Trim(id, "0123456789abcdef") == ""
}

// traversable makes dirs (0711: traversable, not listable).
func traversable(dirs ...string) error {
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o711); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o711)
	}
	return nil
}

// MakeDirs creates the sandbox's directory tree.
func (l *Local) MakeDirs(sandbox string) error {
	d, err := l.dirs(sandbox)
	if err != nil {
		return err
	}
	return l.prepareDirs(d)
}

// dirs: sandbox's directories; the name is one path component.
func (l *Local) dirs(sandbox string) (sandboxDirs, error) {
	if !validName(sandbox) {
		return sandboxDirs{}, fmt.Errorf("sandbox name %q", sandbox)
	}
	return l.layout().sandbox(sandbox), nil
}

func validName(n string) bool {
	return n != "" && n != "." && n != ".." && len(n) <= 128 && !strings.ContainsAny(n, "/\x00\n")
}

// prepareDirs: Dir, runners/ and the sandbox's dir traversable only (their
// files are root's), the overlay root listable.
func (l *Local) prepareDirs(d sandboxDirs) error {
	ly := l.layout()
	if err := traversable(ly.dir, ly.runners(), d.dir); err != nil {
		return err
	}
	for dir, mode := range map[string]os.FileMode{d.upper(): 0o755, d.work(): 0o700, d.merged(): 0o755, d.docker(): 0o710} {
		if err := os.MkdirAll(dir, mode); err != nil {
			return err
		}
		if err := os.Chmod(dir, mode); err != nil {
			return err
		}
	}
	return nil
}

// PrepareRoot mounts the sandbox's overlay root (dirs from MakeDirs) and
// writes the files the helper needs.
func (l *Local) PrepareRoot(p Prepare) error {
	d, err := l.dirs(p.Sandbox)
	if err != nil {
		return err
	}
	if !l.HasImage(p.ImageID) {
		return fmt.Errorf("image %s is not unpacked", p.ImageID)
	}
	lower := l.layout().rootfs(p.ImageID)
	if err := l.checkSpec(d, p.Spec); err != nil {
		return err
	}
	if err := l.prepareDirs(d); err != nil {
		return err
	}
	if p.Sticky != "" {
		if err := l.restoreSticky(d, p.Sticky, p.ImageID); err != nil {
			return err
		}
	}
	if err := l.mountOrUserns(d, &p, lower); err != nil {
		return err
	}
	b, _ := json.Marshal(p.Spec)
	// All 0600, root's: the spec may carry secrets (a runner's registration
	// config). A userns sandbox gets its spec from its parent over a pipe.
	for path, data := range map[string][]byte{
		filepath.Join(d.dir, "holder"): []byte(p.Holder + "\n"), d.lower(): []byte(lower + "\n"), d.spec(): b,
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			return err
		}
	}
	return nil
}

// mountOrUserns: with a user namespace the helper mounts the overlay over
// an ID-mapped lower when the sandbox starts; here the sandbox gets its
// range and its dirs the range's ownership. Without, the overlay is
// mounted here and the files written into it.
func (l *Local) mountOrUserns(d sandboxDirs, p *Prepare, lower string) error {
	if l.Slots == nil {
		p.Spec.Userns, p.Spec.Net, p.Spec.ResolvConf = nil, nil, ""
		if err := l.Sys.MountOverlay(lower, d.upper(), d.work(), d.merged()); err != nil {
			return err
		}
		if p.ResolvConf != "" {
			_ = os.WriteFile(filepath.Join(d.merged(), "etc", "resolv.conf"), []byte(p.ResolvConf), 0o644)
		}
		return os.WriteFile(filepath.Join(d.merged(), "etc", "hostname"), []byte(p.Hostname+"\n"), 0o644)
	}
	return l.usernsPrepare(d, p)
}

// usernsPrepare: claim the sandbox's range, chown its dirs to the range's
// base uid, and put resolv.conf into the spec (the child writes it into
// the overlay, which isn't mounted yet).
func (l *Local) usernsPrepare(d sandboxDirs, p *Prepare) error {
	if p.Spec.Net == nil || p.Spec.Net.If == "" {
		return errors.New("user namespace: the sandbox's network (holder interface, address, gateway) is unknown")
	}
	if err := l.pruneSlots(); err != nil {
		return err
	}
	r, err := l.Slots.Claim(p.Sandbox)
	if err != nil {
		return err
	}
	p.Spec.Userns = &rootplan.UsernsSpec{UIDBase: int(r.Base), UIDSize: int(r.Size)}
	for _, dir := range []string{d.upper(), d.work(), d.docker()} {
		if err := chownFunc(dir, int(r.Base), int(r.Base)); err != nil {
			return err
		}
	}
	p.Spec.ResolvConf = p.ResolvConf
	return nil
}

// pruneSlots frees the ranges of sandboxes whose directory is gone
// (removed without CleanupRoot).
func (l *Local) pruneSlots() error {
	return l.Slots.Prune(func(owner string) bool {
		_, err := os.Stat(l.layout().sandbox(owner).dir)
		return errors.Is(err, os.ErrNotExist)
	})
}

// checkSpec: the spec's root is this sandbox's merged dir, its binds are
// its own Docker dir or allowed host paths, and it is a valid plan.
func (l *Local) checkSpec(d sandboxDirs, s rootplan.Spec) error {
	if s.Root != d.merged() {
		return fmt.Errorf("sandbox root %q is not the sandbox's", s.Root)
	}
	for _, b := range s.Binds {
		if b.Source != d.docker() && l.Allowed != nil && !l.Allowed(b.Source) {
			return fmt.Errorf("sandbox bind %s: not an allowed host path", b.Source)
		}
	}
	_, err := rootplan.Plan(s)
	return err
}

// CleanupRoot unmounts and deletes the sandbox's directory (with a user
// namespace: also the ID-mapped lower the helper mounted) and frees its
// range.
func (l *Local) CleanupRoot(sandbox string) error {
	d, err := l.dirs(sandbox)
	if err != nil {
		return err
	}
	if err := l.Sys.Unmount(d.merged()); err != nil {
		return fmt.Errorf("unmount %s: %w", d.merged(), err)
	}
	_ = l.Sys.Unmount(d.idlower())
	if err := l.keepSticky(d); err != nil {
		return err
	}
	if err := os.RemoveAll(d.dir); err != nil {
		return err
	}
	if l.Slots != nil {
		return l.Slots.Release(sandbox)
	}
	return nil
}

// NetPid: recorded by the helper in the sandbox's dir (root's, 0711), not
// in its root, so the sandbox can't redirect it.
func (l *Local) NetPid(sandbox string) (int, error) {
	d, err := l.dirs(sandbox)
	if err != nil {
		return 0, err
	}
	b, err := os.ReadFile(d.netpid())
	if err != nil {
		return 0, err
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return 0, fmt.Errorf("netpid of %s: %q", sandbox, b)
	}
	return pid, nil
}

// StartUnit starts the sandbox's unit with the helper.
func (l *Local) StartUnit(u UnitRequest) error {
	d, err := l.dirs(u.Sandbox)
	if err != nil {
		return err
	}
	if len(l.Helper) == 0 {
		return errors.New("hostrun: no helper argv")
	}
	argv := append(append([]string(nil), l.Helper...), d.spec())
	return l.Sys.StartUnit(Unit{Name: u.Unit, Slice: u.Slice, NetPid: u.NetPid, Argv: argv, Limits: u.Limits})
}

// StopUnit stops a sandbox's unit.
func (l *Local) StopUnit(unit string) error { return l.Sys.StopUnit(unit) }

// UnitActive reports whether a sandbox's unit runs.
func (l *Local) UnitActive(unit string) bool { return l.Sys.UnitActive(unit) }

// ReadFile reads at most sandbox.MaxReadFile bytes of a file inside the
// sandbox's root. Symlinks the sandbox planted can't lead out of it
// (os.Root), so the root side never reads host files for it.
func (l *Local) ReadFile(sandbox, path string) ([]byte, error) {
	d, err := l.dirs(sandbox)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(d.merged())
	if err != nil {
		return nil, err
	}
	defer r.Close()
	f, err := r.Open(strings.TrimPrefix(filepath.Clean("/"+path), "/"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxReadFile))
}

// maxReadFile is sandbox.MaxReadFile.
const maxReadFile = sbx.MaxReadFile
