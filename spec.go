package sandbox

import (
	"fmt"
	"io"
	"net/netip"
	"path/filepath"
	"regexp"
	"strings"
)

// Network selects the sandbox's network namespace.
type Network string

const (
	// NetworkNone gives the sandbox its own loopback-only network (no egress).
	// It is the default.
	NetworkNone Network = "none"
	// NetworkHost shares the host network namespace.
	NetworkHost Network = "host"
)

// Named reports whether n names an engine network (e.g. a Docker bridge the
// host operator made), rather than none or host. Needs FeatureNetworkNamed.
func (n Network) Named() bool { return n != "" && n != NetworkNone && n != NetworkHost }

// Mount binds a host directory into the sandbox.
type Mount struct {
	Source   string // absolute host path
	Target   string // absolute path inside the sandbox
	ReadOnly bool
	// Receive: mounts the host makes below Source later show up inside
	// (slave propagation; FeatureMountsReceive). Source must be on a shared
	// mount for that.
	Receive bool
}

// FS tunes the sandbox's filesystem; zero values keep the backend's
// defaults.
type FS struct {
	// TmpBytes > 0: /tmp is a tmpfs of this size, counted against the
	// sandbox's memory (FeatureTmpfs); TmpNoexec mounts it noexec.
	TmpBytes  int64
	TmpNoexec bool
	ShmBytes  int64 // > 0: size of /dev/shm (FeatureShm)
	// ReadOnlyPaths are made read-only inside the sandbox, even for its
	// root (FeatureReadOnlyPaths); absolute, existing in the image.
	ReadOnlyPaths []string
}

// Limits bounds a sandbox's resources. Zero means unlimited.
type Limits struct {
	CPUMillis   int64 // milli-CPUs (1000 = one core)
	MemoryBytes int64 // memory limit, no swap
	Pids        int64 // maximum number of processes
	// Floors (FeatureLimitFloors): what the sandbox keeps under contention.
	CPUShares      int64  // relative CPU weight (1024 = one default share); 0 = default
	MemoryLowBytes int64  // memory protected from reclaim; 0 = none
	IOWeight       uint16 // relative block IO weight (10-1000); 0 = default
	IO             IOLimits
	// Parent is the cgroup parent (FeatureLimitParent): a systemd slice
	// ("x.slice") or an absolute cgroup path whose own limits cap the
	// sandbox together with its siblings; "" = the backend's default.
	Parent string
}

// IOLimits throttle block IO on one host device (FeatureLimitIO); a rate 0
// is unlimited.
type IOLimits struct {
	Device              string // host block device "major:minor"
	ReadBps, WriteBps   uint64
	ReadIOPS, WriteIOPS uint64
}

// Set reports whether a rate is set.
func (l IOLimits) Set() bool {
	return l.ReadBps > 0 || l.WriteBps > 0 || l.ReadIOPS > 0 || l.WriteIOPS > 0
}

// HasFloors reports whether a floor is set.
func (l Limits) HasFloors() bool { return l.CPUShares > 0 || l.MemoryLowBytes > 0 || l.IOWeight > 0 }

// IsZero reports whether no limit is set.
func (l Limits) IsZero() bool { return l == Limits{} }

// IDMapping is one user-namespace id range: ContainerID..+Size maps to
// HostID..+Size.
type IDMapping struct {
	ContainerID uint32
	HostID      uint32
	Size        uint32
}

// RootFS describes the sandbox's root filesystem.
type RootFS struct {
	// Dir is an unpacked image rootfs. Backends that support it lay a
	// per-sandbox writable layer over it, so the directory is never changed.
	// Empty = the backend's default root (e.g. read-only host system dirs).
	Dir string
	// ReadOnly mounts the root read-only.
	ReadOnly bool
}

// Spec describes one sandbox. Backends reject fields they cannot honour
// (see Features), naming the field.
type Spec struct {
	Owner  string // owning client; every operation checks it
	Name   string // unique per owner; becomes part of the backend's id
	RootFS RootFS
	// Image is a container image reference for backends with FeatureImage
	// (engine backends); empty = the backend's default image.
	Image string
	// ImageAuth pulls Image with registry credentials (FeatureImageAuth).
	// It is never serialized and prints redacted.
	ImageAuth RegistryAuth `json:"-"`
	Init      []string     // init process argv; empty = the backend's idle wait (exec mode)
	// ImageInit runs the image's own entrypoint and command as the init
	// (FeatureImageInit; Init must be empty): a service such as a database.
	ImageInit bool
	Env       []string // environment of the init process
	Mounts    []Mount
	Network   Network // "" = NetworkNone; any other name = an engine network
	// ShareNetwork names another sandbox of the same owner whose network
	// namespace this one joins (FeatureNetworkShare): each reaches the
	// other on loopback. Network, DNS and Hosts must be empty then.
	ShareNetwork string
	// Hosts are extra host name entries (/etc/hosts; FeatureHosts).
	Hosts []HostEntry
	// DNS lists resolver addresses for the sandbox (FeatureDNS); empty =
	// the backend's default.
	DNS    []string
	Limits Limits
	FS     FS
	UIDMap []IDMapping // user-namespace uid ranges; empty = backend default
	GIDMap []IDMapping // user-namespace gid ranges
	Labels map[string]string
	// Keep keeps the sandbox's state from one sandbox to the next with the
	// same key (FeatureKeep); zero = nothing is kept.
	Keep Keep
}

// RegistryAuth are registry credentials for one image pull; zero =
// anonymous.
type RegistryAuth struct{ Username, Password string }

// Set reports whether a holds credentials.
func (a RegistryAuth) Set() bool { return a != RegistryAuth{} }

// String never shows the password.
func (a RegistryAuth) String() string {
	if !a.Set() {
		return "{}"
	}
	return "{" + a.Username + " ***}"
}

// GoString is String (%#v).
func (a RegistryAuth) GoString() string { return a.String() }

// HostEntry makes Name resolve to Addr inside the sandbox.
type HostEntry struct {
	Name string // a host name: 1-63 chars of [A-Za-z0-9_.-]
	Addr string // an IP address
}

// Keep is a sandbox state kept across sandboxes: on removal the root
// filesystem is saved under Key (removal fails if it can't be, so nothing is
// lost), and the next sandbox with Key starts from it while it was saved on
// the same image (else it starts over). Volumes keep their data in the
// engine's named volumes instead (data the root can't hold, e.g. nested
// overlay). Bind mounts are never saved. One sandbox per key at a time is
// the caller's job.
type Keep struct {
	Key     string // ValidKeepName; "" = off. The owner must be one as well.
	Volumes []KeepVolume
}

// KeepVolume is a kept named volume at Target.
type KeepVolume struct {
	Name   string // ValidKeepName, unique per Keep
	Target string // absolute path inside the sandbox
}

// ValidKeepName reports whether s is a usable key, volume name or keeping
// owner: at most 100 chars of Docker's image name grammar for one path
// component (lowercase letters and digits, joined by '.', '_', '__' or
// dashes), so it fits engine image and volume names.
func ValidKeepName(s string) bool { return len(s) <= 100 && keepName.MatchString(s) }

var keepName = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*$`)

// keepProblems checks the kept state's key, volume names and targets.
func (s Spec) keepProblems() []string {
	k := s.Keep
	if k.Key == "" {
		if len(k.Volumes) > 0 {
			return []string{"keep volumes need a keep key"}
		}
		return nil
	}
	var errs []string
	if !ValidKeepName(k.Key) {
		errs = append(errs, fmt.Sprintf("keep key %q must be 1-100 chars of [a-z0-9] joined by ., _, __ or dashes", k.Key))
	}
	if !ValidKeepName(s.Owner) {
		errs = append(errs, fmt.Sprintf("owner %q can't keep state: it must be 1-100 chars of [a-z0-9] joined by ., _, __ or dashes", s.Owner))
	}
	seen := map[string]bool{}
	for _, m := range s.Mounts {
		seen["target "+m.Target] = true
	}
	for _, v := range k.Volumes {
		if !ValidKeepName(v.Name) || seen["name "+v.Name] {
			errs = append(errs, fmt.Sprintf("keep volume name %q must be unique, 1-100 chars of [a-z0-9], single [_.-] between them", v.Name))
		}
		if !cleanAbs(v.Target) || v.Target == "/" || seen["target "+v.Target] {
			errs = append(errs, fmt.Sprintf("keep volume target %q must be absolute, clean, not / and not another mount's", v.Target))
		}
		seen["name "+v.Name], seen["target "+v.Target] = true, true
	}
	return errs
}

// Validate checks the backend-independent rules of a spec.
func (s Spec) Validate() error {
	var errs []string
	if strings.TrimSpace(s.Owner) == "" {
		errs = append(errs, "owner is required")
	}
	if !validName(s.Name) {
		errs = append(errs, fmt.Sprintf("name %q must be 1-64 chars of [A-Za-z0-9_.-]", s.Name))
	}
	errs = append(errs, s.networkProblems()...)
	if strings.ContainsAny(s.Image, " \t\n") {
		errs = append(errs, fmt.Sprintf("image %q must not contain spaces", s.Image))
	}
	if a := s.ImageAuth; a.Set() && (a.Username == "" || a.Password == "" || s.Image == "") {
		errs = append(errs, "image auth needs an image, a username and a password")
	}
	errs = append(errs, s.pathProblems()...)
	errs = append(errs, s.keepProblems()...)
	if len(errs) > 0 {
		return fmt.Errorf("%w: %s", ErrInvalidSpec, strings.Join(errs, "; "))
	}
	return nil
}

// networkProblems checks the named network and the DNS servers.
func (s Spec) networkProblems() []string {
	var errs []string
	if s.Network.Named() && !validName(string(s.Network)) {
		errs = append(errs, fmt.Sprintf("network %q must be %q, %q or 1-64 chars of [A-Za-z0-9_.-]", s.Network, NetworkNone, NetworkHost))
	}
	for _, d := range s.DNS {
		if _, err := netip.ParseAddr(d); err != nil {
			errs = append(errs, fmt.Sprintf("dns %q must be an IP address", d))
		}
	}
	return append(errs, s.serviceProblems()...)
}

// serviceProblems checks host entries, a shared network and the image init.
func (s Spec) serviceProblems() []string {
	var errs []string
	for _, h := range s.Hosts {
		if _, err := netip.ParseAddr(h.Addr); err != nil || !ValidHostName(h.Name) {
			errs = append(errs, fmt.Sprintf("host %q -> %q needs a host name of 1-63 chars of [A-Za-z0-9_.-] and an IP address", h.Name, h.Addr))
		}
	}
	if s.ShareNetwork != "" && (!validName(s.ShareNetwork) || s.ShareNetwork == s.Name || s.Network != "" || len(s.DNS) > 0 || len(s.Hosts) > 0) {
		errs = append(errs, fmt.Sprintf("share network %q must name another sandbox, without network, dns or hosts", s.ShareNetwork))
	}
	if s.ImageInit && len(s.Init) > 0 {
		errs = append(errs, "image init needs an empty init")
	}
	return errs
}

// ValidHostName reports whether s is a usable HostEntry name.
func ValidHostName(s string) bool { return len(s) <= 63 && validName(s) && s[0] != '.' && s[0] != '-' }

// pathProblems checks mount and rootfs paths.
func (s Spec) pathProblems() []string {
	var errs []string
	for _, m := range s.Mounts {
		if !cleanAbs(m.Source) || !cleanAbs(m.Target) || m.Target == "/" {
			errs = append(errs, fmt.Sprintf("mount %q -> %q needs absolute, clean paths and a target other than /", m.Source, m.Target))
		}
	}
	for _, p := range s.FS.ReadOnlyPaths {
		if !cleanAbs(p) || p == "/" {
			errs = append(errs, fmt.Sprintf("read-only path %q must be absolute, clean and not /", p))
		}
	}
	if io := s.Limits.IO; io.Set() && !validDevice(io.Device) {
		errs = append(errs, fmt.Sprintf("io limits need a device \"major:minor\", have %q", io.Device))
	}
	if p := s.Limits.Parent; p != "" && !validParent(p) {
		errs = append(errs, fmt.Sprintf("cgroup parent %q must be a slice name (x.slice) or an absolute, clean path", p))
	}
	if s.FS.TmpNoexec && s.FS.TmpBytes <= 0 {
		errs = append(errs, "tmp noexec needs a tmpfs size")
	}
	if s.RootFS.Dir != "" && !cleanAbs(s.RootFS.Dir) {
		errs = append(errs, fmt.Sprintf("rootfs %q must be an absolute, clean path", s.RootFS.Dir))
	}
	return errs
}

// EffectiveNetwork returns the network mode with the default applied.
func (s Spec) EffectiveNetwork() Network {
	if s.Network == "" {
		return NetworkNone
	}
	return s.Network
}

func validParent(p string) bool {
	if strings.HasPrefix(p, "/") {
		return cleanAbs(p) && p != "/"
	}
	name, ok := strings.CutSuffix(p, ".slice")
	return ok && name != "" && strings.Trim(name, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.:-") == ""
}

func validDevice(d string) bool {
	maj, min, ok := strings.Cut(d, ":")
	return ok && digits(maj) && digits(min)
}

func digits(s string) bool {
	return s != "" && strings.Trim(s, "0123456789") == ""
}

func cleanAbs(p string) bool { return p != "" && filepath.IsAbs(p) && filepath.Clean(p) == p }

func validName(n string) bool {
	if n == "" || len(n) > 64 {
		return false
	}
	for _, r := range n {
		ok := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.'
		if !ok {
			return false
		}
	}
	return true
}

// ProcessSpec is one process to run in a sandbox (exec mode).
type ProcessSpec struct {
	Args   []string // Args[0] is the command
	Env    []string // complete environment; nothing is inherited
	Stdin  io.Reader
	Stdout io.Writer // nil = discard
	Stderr io.Writer // nil = discard; backends without separate stderr reject a non-nil value
	// Files are written into the sandbox before the process starts
	// (path inside the sandbox → content). Backend feature FeatureExecFiles.
	Files map[string]string
}

// ExitStatus is how a process ended.
type ExitStatus struct {
	Code int // exit code; -1 when the process did not exit normally
}
