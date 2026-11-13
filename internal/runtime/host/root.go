package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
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
	StickyReset(key string) error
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
	Sticky                  string // key: start from / keep into sticky/<key> (rfc GHA-026)
	ResolvConf, Hostname    string
	Spec                    sandbox.Spec // Root and bind sources are checked by Local
	// (rfc GHA-026 §5: Spec.Userns != nil means the runner runs in a user
	// namespace; the child mounts the overlay itself over an ID-mapped
	// lower, so PrepareRoot only chowns the runner's dirs to the range's
	// base uid.)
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
	if p.Sticky != "" {
		if err := l.restoreSticky(ly, p.Sticky, p.ImageID); err != nil {
			return err
		}
	}
	if err := l.mountOrUserns(ly, &p, lower); err != nil {
		return err
	}
	b, _ := json.Marshal(p.Spec)
	// The spec and the lower path are 0644 (not 0600): with a user namespace
	// the runner's root (mapped to an unprivileged host uid) must read them.
	// They hold no secrets (paths, resolv.conf, hostname, mount flags).
	for path, data := range map[string][]byte{
		filepath.Join(ly.dir, "holder"): []byte(p.Holder + "\n"), filepath.Join(ly.dir, "lower"): []byte(lower + "\n"),
		ly.spec(): b,
	} {
		mode := os.FileMode(0o600)
		if path == ly.spec() || path == filepath.Join(ly.dir, "lower") {
			mode = 0o644
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			return err
		}
	}
	return nil
}

// mountOrUserns: with a user namespace, the child mounts the overlay itself
// (ID-mapped lower, in its own user and mount namespaces); here the runner's
// dirs only get the range's ownership so the child can write them. Without,
// the overlay is mounted here and the files written into it.
func (l *Local) mountOrUserns(ly layout, p *Prepare, lower string) error {
	if p.Spec.Userns == nil || p.Spec.Userns.UIDSize <= 0 {
		if err := l.Sys.MountOverlay(lower, ly.upper(), ly.work(), ly.merged()); err != nil {
			return err
		}
		if p.ResolvConf != "" {
			_ = os.WriteFile(filepath.Join(ly.merged(), "etc", "resolv.conf"), []byte(p.ResolvConf), 0o644)
		}
		return os.WriteFile(filepath.Join(ly.merged(), "etc", "hostname"), []byte(p.Hostname+"\n"), 0o644)
	}
	return usernsPrepare(ly, p)
}

// usernsPrepare: chown the runner's dirs to the range's base uid, write the
// slot file, and put resolv.conf into the spec (the child writes it into
// the overlay it mounts; the parent can't, the overlay isn't mounted yet).
func usernsPrepare(ly layout, p *Prepare) error {
	base := p.Spec.Userns.UIDBase
	if os.Geteuid() == 0 { // tests run unprivileged: the chown is verified live
		for _, d := range []string{ly.upper(), ly.work(), ly.docker()} {
			if err := os.Chown(d, base, base); err != nil {
				return err
			}
		}
	}
	if err := os.WriteFile(filepath.Join(ly.dir, "userns-slot"),
		[]byte(strconv.Itoa(slotOf(base))+"\n"), 0o600); err != nil {
		return err
	}
	// the child writes resolv.conf into the overlay it mounts itself
	p.Spec.ResolvConf = p.ResolvConf
	return nil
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

// prepareDirs: Dir traversable; runners/ listable (a dropped daemon lists
// it for the userns range allocation); the overlay root listable.
func prepareDirs(ly layout) error {
	for _, d := range []string{Dir, filepath.Dir(ly.dir)} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o755)
	}
	if err := os.MkdirAll(ly.dir, 0o755); err != nil {
		return err
	}
	_ = os.Chmod(ly.dir, 0o755)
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

// CleanupRoot unmounts and deletes the runner's directory (with a user
// namespace: also the ID-mapped lower the helper mounted).
func (l *Local) CleanupRoot(runner string) error {
	ly := l.runner(runner)
	if err := l.Sys.Unmount(ly.merged()); err != nil {
		return fmt.Errorf("unmount %s: %w", ly.merged(), err)
	}
	_ = l.Sys.Unmount(filepath.Join(ly.dir, "idlower"))
	if err := l.keepSticky(ly); err != nil {
		return err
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

// Sticky host runners (rfc GHA-026): the state of key k lives in
// sticky/<k>/{upper,docker} with the image id it was built on in
// sticky/<k>/base; a runner started for k takes them over (rename, so a
// state is never used by two runners) and gives them back on cleanup.

func stickyDir(key string) string { return filepath.Join(Dir, "sticky", key) }

// restoreSticky moves key's kept state into the runner (same image only;
// a state built on another image is dropped). Records the key.
func (l *Local) restoreSticky(ly layout, key, imageID string) error {
	if !stickyKeyRE.MatchString(key) {
		return fmt.Errorf("sticky key %q", key)
	}
	sd := stickyDir(key)
	if err := os.WriteFile(filepath.Join(ly.dir, "sticky"), []byte(key+"\n"+imageID+"\n"), 0o600); err != nil {
		return err
	}
	base, err := os.ReadFile(filepath.Join(sd, "base"))
	if err != nil {
		return nil // nothing kept yet
	}
	if strings.TrimSpace(string(base)) != imageID {
		return os.RemoveAll(sd) // built on another runner image: start over
	}
	for _, d := range []struct{ from, to string }{{filepath.Join(sd, "upper"), ly.upper()}, {filepath.Join(sd, "docker"), ly.docker()}} {
		if _, err := os.Stat(d.from); err != nil {
			continue
		}
		if err := os.RemoveAll(d.to); err != nil {
			return err
		}
		if err := os.Rename(d.from, d.to); err != nil {
			return fmt.Errorf("restore sticky state: %w", err)
		}
	}
	return nil
}

// keepSticky moves a sticky runner's upper and docker dirs back to its key
// (after the overlay is unmounted).
func (l *Local) keepSticky(ly layout) error {
	b, err := os.ReadFile(filepath.Join(ly.dir, "sticky"))
	if err != nil {
		return nil // not sticky
	}
	f := strings.Fields(string(b))
	if len(f) != 2 || !stickyKeyRE.MatchString(f[0]) {
		return nil
	}
	sd := stickyDir(f[0])
	if err := os.MkdirAll(sd, 0o700); err != nil {
		return err
	}
	for _, d := range []struct{ from, to string }{{ly.upper(), filepath.Join(sd, "upper")}, {ly.docker(), filepath.Join(sd, "docker")}} {
		_ = os.RemoveAll(d.to)
		if err := os.Rename(d.from, d.to); err != nil {
			return fmt.Errorf("keep sticky state: %w", err)
		}
	}
	return os.WriteFile(filepath.Join(sd, "base"), []byte(f[1]+"\n"), 0o600)
}

// StickyReset drops key's kept state.
func (l *Local) StickyReset(key string) error {
	if !stickyKeyRE.MatchString(key) {
		return fmt.Errorf("sticky key %q", key)
	}
	return os.RemoveAll(stickyDir(key))
}

// stickyKeyRE: a key as stored (owner key with "/" -> "_").
var stickyKeyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,99}$`)

// StickyKey maps an owner key ("p/ci") to a directory name.
func StickyKey(key string) string { return strings.ToLower(strings.ReplaceAll(key, "/", "_")) }
