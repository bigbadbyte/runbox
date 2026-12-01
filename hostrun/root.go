package hostrun

import (
	"io"
	"path/filepath"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
)

// Root is everything a host sandbox needs root for (gha-scaleset rfc
// GHA-026 §4). The backend names sandboxes and images only; the
// implementation builds every path itself under its directory. Local is
// the in-process implementation; a frontend whose main process drops root
// implements Root over its privileged helper (which runs Local).
type Root interface {
	RootImages
	RootFS
	RootUnits
}

// RootImages are the unpacked images (sandbox roots' lower layers).
type RootImages interface {
	HasImage(id string) bool
	// UnpackImage reads an image export tar from r into rootfs/<id>.
	UnpackImage(id string, r io.Reader) error
}

// RootFS are the sandboxes' roots.
type RootFS interface {
	// MakeDirs creates the sandbox's directory tree (before its holder
	// container, which binds the sandbox's Docker data dir).
	MakeDirs(sandbox string) error
	PrepareRoot(p Prepare) error
	CleanupRoot(sandbox string) error
	StickyReset(key string) error
	// ReadFile reads a file inside the sandbox's root, never outside it.
	ReadFile(sandbox, path string) ([]byte, error)
	// NetPid is the pid whose network namespace is the sandbox's when it
	// isn't the holder's (user namespace).
	NetPid(sandbox string) (int, error)
}

// RootUnits are the sandboxes' systemd units.
type RootUnits interface {
	StartUnit(u UnitRequest) error
	StopUnit(unit string) error
	UnitActive(unit string) bool
}

// Prepare is one sandbox's root: an overlay on rootfs/<ImageID>, files
// inside.
type Prepare struct {
	Sandbox, ImageID, Holder string
	Sticky                   string // key: start from / keep into sticky/<key>
	ResolvConf, Hostname     string
	// Spec: Root and bind sources are checked by Local; Userns is set by
	// Local (the root side's choice, never the request's).
	Spec rootplan.Spec
}

// UnitRequest starts a sandbox's unit.
type UnitRequest struct {
	Sandbox, Unit, Slice string
	NetPid               int // the helper joins this process's network namespace (the holder)
	Limits               UnitLimits
}

// UnitLimits are the unit's resource limits (0 = none).
type UnitLimits struct {
	CPUMillis, MemoryBytes, Pids int64
	CPUShares, MemoryLowBytes    int64
	IOWeight                     uint16
}

// DefaultDir is gha-scaleset's runner.sandbox.host.dir default. Not under
// a daemon's 0700 state dir: the overlay's lower and upper are resolved
// for the sandbox's own users too.
const DefaultDir = "/var/lib/gha-host-runners"

// layout is the directory tree under Dir.
type layout struct{ dir string }

func (l layout) rootfs(id string) string { return filepath.Join(l.dir, "rootfs", id) }
func (l layout) runners() string         { return filepath.Join(l.dir, "runners") }
func (l layout) sticky(key string) string {
	return filepath.Join(l.dir, "sticky", key)
}
func (l layout) sandbox(name string) sandboxDirs {
	return sandboxDirs{filepath.Join(l.runners(), name)}
}

// sandboxDirs are one sandbox's directories.
type sandboxDirs struct{ dir string }

func (d sandboxDirs) upper() string   { return filepath.Join(d.dir, "upper") }
func (d sandboxDirs) work() string    { return filepath.Join(d.dir, "work") }
func (d sandboxDirs) merged() string  { return filepath.Join(d.dir, "merged") }
func (d sandboxDirs) docker() string  { return filepath.Join(d.dir, "docker") } // the sandbox's own Docker data
func (d sandboxDirs) spec() string    { return filepath.Join(d.dir, "sandbox.json") }
func (d sandboxDirs) netpid() string  { return filepath.Join(d.dir, "netpid") }
func (d sandboxDirs) lower() string   { return filepath.Join(d.dir, "lower") }
func (d sandboxDirs) idlower() string { return filepath.Join(d.dir, "idlower") }
func (d sandboxDirs) stickyF() string { return filepath.Join(d.dir, "sticky") }

// SandboxDirs: the root and Docker data dir of sandbox name under dir (the
// frontend's helper policy allows exactly these).
func SandboxDirs(dir, name string) (root, docker string) {
	d := layout{dir}.sandbox(name)
	return d.merged(), d.docker()
}
