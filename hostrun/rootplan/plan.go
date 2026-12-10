// Package rootplan describes the root a host sandbox runs in (ported from
// gha-scaleset's internal/runtime/host/sandbox, its rfc GHA-017 §3):
// what to mount where, in which order, as a pure plan. The host runtime's
// helper (package hostrun) executes it inside the sandbox's fresh mount, pid,
// uts, ipc and cgroup namespaces, then pivots into Root and execs Argv.
//
// What it protects from (accidents of trusted jobs, not deliberate escapes):
// the root is a copy-on-write overlay (rm -rf /, apt-get remove land in the
// sandbox's own upper layer), /dev has no block devices (and systemd's device
// policy denies opening any that get created), /sys is read-only, the old
// root is detached so no path leads back to the host's.
package rootplan

import (
	"errors"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Spec is what the helper gets from the daemon (a 0600 root-owned JSON
// file; it carries the sandbox's registration config).
type Spec struct {
	Root     string   // overlay mount point of the sandbox's root (host path)
	Hostname string   // sandbox name
	Binds    []Bind   // host dirs mounted into the root, in order
	Env      []string // the entrypoint's environment
	Argv     []string // the entrypoint (the sandbox image's)
	// gha-scaleset's runner.sandbox (rfc GHA-026): sizes in MiB (0 = unbounded), noexec /tmp,
	// paths made read-only inside the sandbox.
	TmpMB     int64    `json:",omitempty"`
	TmpNoexec bool     `json:",omitempty"`
	ShmMB     int64    `json:",omitempty"`
	RunMB     int64    `json:",omitempty"`
	ReadOnly  []string `json:",omitempty"`
	// ResolvConf: written to /etc/resolv.conf after the overlay is mounted
	// (the child mounts it, so the parent can't write into it beforehand).
	ResolvConf string `json:",omitempty"`
	// Userns: the sandbox's root maps to this host uid range (rfc GHA-026 §5).
	Userns *UsernsSpec `json:",omitempty"`
	// Net (with Userns): the sandbox's own network namespace; the helper
	// moves the holder's interface into it and the sandbox configures it
	// (joining the holder's namespace doesn't work: its sysfs superblock is
	// owned by the initial user namespace and the sandbox would have no
	// NET_ADMIN over it).
	Net *NetSpec `json:",omitempty"`
}

// NetSpec: the holder's network namespace for a userns sandbox.
type NetSpec struct {
	If        string // interface moved in (the holder's, e.g. eth0)
	IP        string // its address (the holder's, from Docker's IPAM)
	PrefixLen int
	GW        string // default gateway (the sandbox network's)
}

// UsernsSpec is the sandbox's user namespace range.
type UsernsSpec struct {
	UIDBase int
	UIDSize int
}

// Bind is one host directory inside the sandbox.
type Bind struct {
	Source   string // host path
	Target   string // absolute path inside the sandbox
	ReadOnly bool
	// Slave: mounts made on Source later (per-job volumes attached on
	// JobStarted) propagate in.
	Slave bool
}

// Kind of a plan step.
type Kind int

// Step kinds.
const (
	Mount     Kind = iota // mount(Source, Target, FSType, Flags, Data)
	Remount               // bind remount of Target read-only, keeping its other flags
	Propagate             // mount("", Target, "", Flags): propagation change
	Mkdir                 // directory Target (and parents)
	Touch                 // empty file Target (bind target for a device node)
	Symlink               // symlink Target -> Source
	Pivot                 // pivot_root into Target, detach and remove the old root
	Optional              // the next step is skipped if Source doesn't exist
)

// Mount flags (the Linux values; the plan stays portable and testable).
const (
	FlagRdonly   = 0x1
	FlagNosuid   = 0x2
	FlagNodev    = 0x4
	FlagNoexec   = 0x8
	FlagBind     = 0x1000
	FlagRec      = 0x4000
	FlagPrivate  = 0x40000
	FlagSlave    = 0x80000
	kernelFSBase = FlagNosuid | FlagNodev | FlagNoexec
)

// Step is one operation of the plan.
type Step struct {
	Kind           Kind
	Source, Target string
	FSType, Data   string
	Flags          uintptr
}

// Devices bind-mounted from the host's /dev (character devices every
// sandbox needs; the unit's device policy allows exactly these).
var Devices = []string{"null", "zero", "full", "random", "urandom", "tty"}

// Plan returns the steps that build the sandbox's root, ending with Pivot.
func Plan(s Spec) ([]Step, error) {
	if err := s.validate(); err != nil {
		return nil, err
	}
	r := s.Root
	at := func(p string) string { return filepath.Join(r, p) }
	// Slave, not private: per-job volumes attached later on the host must
	// propagate into the sandbox's slots.
	steps := []Step{{Kind: Propagate, Target: "/", Flags: FlagRec | FlagSlave}}
	steps = append(steps, binds(s.Binds, at)...)
	// /sys read-only, except in a user namespace: a nested privileged
	// container mounts sysfs rw, and the kernel refuses that below a
	// read-only one there. Host-wide files stay unwritable: their owner
	// (host root) is unmapped. Without a user namespace the sandbox's root
	// is host root, so read-only is the protection.
	sysFlags := uintptr(kernelFSBase | FlagRdonly)
	if s.Userns != nil {
		sysFlags = kernelFSBase
	}
	steps = append(steps,
		Step{Kind: Mount, Source: "proc", Target: at("/proc"), FSType: "proc", Flags: kernelFSBase},
		Step{Kind: Mount, Source: "sysfs", Target: at("/sys"), FSType: "sysfs", Flags: sysFlags},
		Step{Kind: Mount, Source: "cgroup2", Target: at("/sys/fs/cgroup"), FSType: "cgroup2", Flags: kernelFSBase},
	)
	steps = append(steps, devSteps(at, s.ShmMB)...)
	tmpFlags := uintptr(FlagNosuid | FlagNodev)
	if s.TmpNoexec {
		tmpFlags |= FlagNoexec
	}
	steps = append(steps,
		Step{Kind: Mount, Source: "tmpfs", Target: at("/run"), FSType: "tmpfs", Flags: FlagNosuid | FlagNodev, Data: "mode=755" + size(s.RunMB)},
		Step{Kind: Mount, Source: "tmpfs", Target: at("/tmp"), FSType: "tmpfs", Flags: tmpFlags, Data: "mode=1777" + size(s.TmpMB)},
	)
	for _, p := range s.ReadOnly { // the image's own paths, after everything is mounted
		t := at(p)
		steps = append(steps, Step{Kind: Optional, Source: t}, Step{Kind: Mount, Source: t, Target: t, Flags: FlagBind | FlagRec},
			Step{Kind: Optional, Source: t}, Step{Kind: Remount, Target: t})
	}
	return append(steps, Step{Kind: Pivot, Target: r}), nil
}

// size renders a tmpfs size option ("" = unbounded).
func size(mb int64) string {
	if mb <= 0 {
		return ""
	}
	return ",size=" + strconv.FormatInt(mb, 10) + "m"
}

// binds mounts the host dirs (volumes, disk dirs, job slots).
func binds(bs []Bind, at func(string) string) []Step {
	var out []Step
	for _, b := range bs {
		t := at(b.Target)
		out = append(out, Step{Kind: Mkdir, Target: t}, Step{Kind: Mount, Source: b.Source, Target: t, Flags: FlagBind | FlagRec})
		if b.ReadOnly {
			out = append(out, Step{Kind: Remount, Target: t})
		}
		if b.Slave {
			out = append(out, Step{Kind: Propagate, Target: t, Flags: FlagRec | FlagSlave})
		}
	}
	return out
}

// devSteps builds a minimal /dev: no block devices, own devpts and shm.
func devSteps(at func(string) string, shmMB int64) []Step {
	out := []Step{{Kind: Mount, Source: "tmpfs", Target: at("/dev"), FSType: "tmpfs", Flags: FlagNosuid | FlagNoexec, Data: "mode=755"}}
	for _, d := range Devices {
		t := at("/dev/" + d)
		out = append(out, Step{Kind: Touch, Target: t}, Step{Kind: Mount, Source: "/dev/" + d, Target: t, Flags: FlagBind})
	}
	out = append(out,
		Step{Kind: Mkdir, Target: at("/dev/net")},
		Step{Kind: Optional, Source: "/dev/net/tun"}, // absent in some containers (Sysbox)
		Step{Kind: Touch, Target: at("/dev/net/tun")},
		Step{Kind: Optional, Source: "/dev/net/tun"},
		Step{Kind: Mount, Source: "/dev/net/tun", Target: at("/dev/net/tun"), Flags: FlagBind},
		Step{Kind: Mkdir, Target: at("/dev/pts")},
		Step{Kind: Mount, Source: "devpts", Target: at("/dev/pts"), FSType: "devpts", Flags: FlagNosuid | FlagNoexec,
			Data: "newinstance,ptmxmode=0666,mode=0620,gid=5"},
		Step{Kind: Symlink, Source: "pts/ptmx", Target: at("/dev/ptmx")},
		Step{Kind: Mkdir, Target: at("/dev/shm")},
		Step{Kind: Mount, Source: "shm", Target: at("/dev/shm"), FSType: "tmpfs", Flags: FlagNosuid | FlagNodev | FlagNoexec, Data: "mode=1777" + size(shmMB)},
		Step{Kind: Symlink, Source: "/proc/self/fd", Target: at("/dev/fd")},
		Step{Kind: Symlink, Source: "/proc/self/fd/0", Target: at("/dev/stdin")},
		Step{Kind: Symlink, Source: "/proc/self/fd/1", Target: at("/dev/stdout")},
		Step{Kind: Symlink, Source: "/proc/self/fd/2", Target: at("/dev/stderr")},
	)
	return out
}

// validate: absolute, clean paths only; no bind may hide the kernel
// filesystems or leave the root.
func (s Spec) validate() error {
	if !filepath.IsAbs(s.Root) || filepath.Clean(s.Root) != s.Root || s.Root == "/" {
		return errors.New("sandbox root must be an absolute, clean path other than /")
	}
	if len(s.Argv) == 0 {
		return errors.New("sandbox: no entrypoint")
	}
	for _, b := range s.Binds {
		if err := b.validate(); err != nil {
			return err
		}
	}
	for _, p := range s.ReadOnly {
		if !path.IsAbs(p) || path.Clean(p) != p || p == "/" || strings.Contains(p, ",") {
			return errors.New("sandbox read-only path " + p + ": absolute, clean, not /")
		}
	}
	return nil
}

func (b Bind) validate() error {
	if !filepath.IsAbs(b.Source) || !path.IsAbs(b.Target) || path.Clean(b.Target) != b.Target || b.Target == "/" {
		return errors.New("sandbox bind " + b.Source + " -> " + b.Target + ": absolute, clean paths only")
	}
	for _, k := range []string{"/proc", "/sys", "/dev", "/run", "/tmp"} {
		if b.Target == k || strings.HasPrefix(b.Target, k+"/") {
			return errors.New("sandbox bind target " + b.Target + " is under " + k + " (owned by the sandbox)")
		}
	}
	return nil
}
