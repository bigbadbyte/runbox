package runc

import (
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/seccomp"
)

// The subset of the OCI runtime spec (config.json) the driver writes. It is
// hand-rolled rather than imported from the runtime-spec module tree. The same
// bundle runs under any OCI runtime binary (runc, runsc, kata-runtime).

// OCISpec is a bundle's config.json.
type OCISpec struct {
	OCIVersion string     `json:"ociVersion"`
	Process    OCIProcess `json:"process"`
	Root       OCIRoot    `json:"root"`
	Hostname   string     `json:"hostname,omitempty"`
	Mounts     []OCIMount `json:"mounts"`
	Linux      OCILinux   `json:"linux"`
}

// OCIProcess is the container's init process.
type OCIProcess struct {
	Terminal        bool       `json:"terminal"`
	User            OCIUser    `json:"user"`
	Args            []string   `json:"args"`
	Env             []string   `json:"env,omitempty"`
	Cwd             string     `json:"cwd"`
	NoNewPrivileges bool       `json:"noNewPrivileges"`
	Capabilities    OCICapsSet `json:"capabilities"`
}

// OCIUser is the uid/gid inside the container.
type OCIUser struct {
	UID uint32 `json:"uid"`
	GID uint32 `json:"gid"`
}

// OCICapsSet lists capabilities; empty slices drop all of them.
type OCICapsSet struct {
	Bounding    []string `json:"bounding"`
	Effective   []string `json:"effective"`
	Permitted   []string `json:"permitted"`
	Inheritable []string `json:"inheritable"`
	Ambient     []string `json:"ambient"`
}

// OCIRoot is the container's root filesystem.
type OCIRoot struct {
	Path     string `json:"path"`
	Readonly bool   `json:"readonly"`
}

// OCIMount is one mount inside the container.
type OCIMount struct {
	Destination string   `json:"destination"`
	Type        string   `json:"type,omitempty"`
	Source      string   `json:"source,omitempty"`
	Options     []string `json:"options,omitempty"`
}

// OCILinux holds the Linux-specific settings.
type OCILinux struct {
	Namespaces    []OCINamespace `json:"namespaces"`
	UIDMappings   []OCIIDMapping `json:"uidMappings,omitempty"`
	GIDMappings   []OCIIDMapping `json:"gidMappings,omitempty"`
	Resources     *OCIResources  `json:"resources,omitempty"`
	CgroupsPath   string         `json:"cgroupsPath,omitempty"`
	MaskedPaths   []string       `json:"maskedPaths,omitempty"`
	ReadonlyPaths []string       `json:"readonlyPaths,omitempty"`
	Seccomp       *seccomp.Linux `json:"seccomp,omitempty"`
}

// OCINamespace is one namespace the container gets.
type OCINamespace struct {
	Type string `json:"type"`
	Path string `json:"path,omitempty"`
}

// OCIIDMapping is one user-namespace id range.
type OCIIDMapping struct {
	ContainerID uint32 `json:"containerID"`
	HostID      uint32 `json:"hostID"`
	Size        uint32 `json:"size"`
}

// OCIResources are the cgroup limits.
type OCIResources struct {
	Memory *OCIMemory `json:"memory,omitempty"`
	CPU    *OCICPU    `json:"cpu,omitempty"`
	Pids   *OCIPids   `json:"pids,omitempty"`
}

// OCIMemory is the memory limit.
type OCIMemory struct {
	Limit *int64 `json:"limit,omitempty"`
}

// OCICPU is the CPU quota.
type OCICPU struct {
	Quota  *int64  `json:"quota,omitempty"`
	Period *uint64 `json:"period,omitempty"`
}

// OCIPids is the process-count limit.
type OCIPids struct {
	Limit int64 `json:"limit,omitempty"`
}

// CPUPeriod is the cgroup v2 cpu.max period (microseconds) quotas use.
const CPUPeriod uint64 = 100000

// BundleSpec is everything BuildOCISpec needs for one container.
type BundleSpec struct {
	Hostname     string
	CgroupsPath  string
	RootfsPath   string
	ReadonlyRoot bool
	Args         []string // init argv
	Env          []string
	Cwd          string // "" = "/"
	Limits       sandbox.Limits
	Network      sandbox.Network // "" = none
	UIDMap       []sandbox.IDMapping
	GIDMap       []sandbox.IDMapping
	Mounts       []sandbox.Mount // read-write unless ReadOnly
	HostBinds    []string        // host dirs bound read-only at the same path
	Seccomp      *seccomp.Linux  // nil = no syscall filter
}

// BuildOCISpec derives the config.json for s. Pure, so it is fully
// unit-testable. The process runs as root inside the container (mapped to an
// unprivileged host uid when a user namespace is set), with no capabilities
// and no_new_privs, under the seccomp filter s.Seccomp.
func BuildOCISpec(s BundleSpec) OCISpec {
	cwd := s.Cwd
	if cwd == "" {
		cwd = "/"
	}
	return OCISpec{
		OCIVersion: "1.1.0",
		Hostname:   s.Hostname,
		Process: OCIProcess{
			Args: s.Args, Env: s.Env, Cwd: cwd,
			NoNewPrivileges: true,
		},
		Root:   OCIRoot{Path: s.RootfsPath, Readonly: s.ReadonlyRoot},
		Mounts: buildMounts(s),
		Linux:  buildLinux(s),
	}
}

func buildLinux(s BundleSpec) OCILinux {
	l := OCILinux{
		Namespaces:    []OCINamespace{{Type: "pid"}, {Type: "ipc"}, {Type: "uts"}, {Type: "mount"}, {Type: "cgroup"}},
		CgroupsPath:   s.CgroupsPath,
		MaskedPaths:   maskedPaths(),
		ReadonlyPaths: readonlyPaths(),
		Resources:     buildResources(s.Limits),
		Seccomp:       s.Seccomp,
	}
	if s.Network != sandbox.NetworkHost {
		l.Namespaces = append(l.Namespaces, OCINamespace{Type: "network"})
	}
	if len(s.UIDMap) > 0 {
		l.Namespaces = append(l.Namespaces, OCINamespace{Type: "user"})
		l.UIDMappings = toOCIMappings(s.UIDMap)
		l.GIDMappings = toOCIMappings(s.GIDMap)
	}
	return l
}

// buildResources maps limits onto cgroup v2; nil when none is set.
func buildResources(r sandbox.Limits) *OCIResources {
	if r.IsZero() {
		return nil
	}
	res := &OCIResources{}
	if r.MemoryBytes > 0 {
		limit := r.MemoryBytes
		res.Memory = &OCIMemory{Limit: &limit}
	}
	if r.Pids > 0 {
		res.Pids = &OCIPids{Limit: r.Pids}
	}
	if r.CPUMillis > 0 {
		quota := r.CPUMillis * int64(CPUPeriod) / 1000
		period := CPUPeriod
		res.CPU = &OCICPU{Quota: &quota, Period: &period}
	}
	return res
}

// buildMounts lists the pseudo-filesystems, the spec mounts and the host binds.
func buildMounts(s BundleSpec) []OCIMount {
	mounts := []OCIMount{
		{Destination: "/proc", Type: "proc", Source: "proc"},
		{Destination: "/dev", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "strictatime", "mode=755", "size=65536k"}},
		{Destination: "/dev/pts", Type: "devpts", Source: "devpts", Options: []string{"nosuid", "noexec", "newinstance", "ptmxmode=0666", "mode=0620"}},
		{Destination: "/dev/shm", Type: "tmpfs", Source: "shm", Options: []string{"nosuid", "noexec", "nodev", "mode=1777", "size=65536k"}},
		{Destination: "/dev/mqueue", Type: "mqueue", Source: "mqueue", Options: []string{"nosuid", "noexec", "nodev"}},
		{Destination: "/sys", Type: "sysfs", Source: "sysfs", Options: []string{"nosuid", "noexec", "nodev", "ro"}},
		{Destination: "/tmp", Type: "tmpfs", Source: "tmpfs", Options: []string{"nosuid", "nodev", "mode=1777", "size=65536k"}},
	}
	for _, m := range s.Mounts {
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		mounts = append(mounts, OCIMount{Destination: m.Target, Type: "bind", Source: m.Source, Options: []string{"rbind", mode, "nosuid", "nodev"}})
	}
	for _, hb := range s.HostBinds {
		mounts = append(mounts, OCIMount{Destination: hb, Type: "bind", Source: hb, Options: []string{"rbind", "ro", "nosuid", "nodev"}})
	}
	return mounts
}

func toOCIMappings(in []sandbox.IDMapping) []OCIIDMapping {
	if len(in) == 0 {
		return nil
	}
	out := make([]OCIIDMapping, len(in))
	for i, m := range in {
		out[i] = OCIIDMapping{ContainerID: m.ContainerID, HostID: m.HostID, Size: m.Size}
	}
	return out
}

func maskedPaths() []string {
	return []string{
		"/proc/acpi", "/proc/asound", "/proc/kcore", "/proc/keys",
		"/proc/latency_stats", "/proc/timer_list", "/proc/timer_stats",
		"/proc/sched_debug", "/proc/scsi", "/sys/firmware", "/sys/devices/virtual/powercap",
	}
}

func readonlyPaths() []string {
	return []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}
}
