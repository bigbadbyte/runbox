package runc

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/seccomp"
)

func sampleBundle() BundleSpec {
	return BundleSpec{
		Hostname: "wisp", CgroupsPath: "/wisp-command/tenant-acme",
		RootfsPath: "/var/lib/rootfs/acme", ReadonlyRoot: true,
		Args: []string{"/bin/sh", "-c", "sleep infinity"}, Env: []string{"PATH=/usr/bin:/bin"},
		Limits:  sandbox.Limits{MemoryBytes: 512 << 20, Pids: 256, CPUMillis: 1500},
		Network: sandbox.NetworkNone,
		UIDMap:  []sandbox.IDMapping{{HostID: 100000, Size: 65536}},
		GIDMap:  []sandbox.IDMapping{{HostID: 100000, Size: 65536}},
		Mounts: []sandbox.Mount{
			{Source: "/host/cache/acme", Target: "/cache"},
			{Source: "/host/ref", Target: "/ref", ReadOnly: true},
		},
		HostBinds: []string{"/bin", "/usr"},
	}
}

func hasNS(s OCISpec, t string) bool {
	return slices.ContainsFunc(s.Linux.Namespaces, func(n OCINamespace) bool { return n.Type == t })
}

func mountAt(s OCISpec, dest string) (OCIMount, bool) {
	for _, m := range s.Mounts {
		if m.Destination == dest {
			return m, true
		}
	}
	return OCIMount{}, false
}

func TestBuildOCISpecCore(t *testing.T) {
	s := BuildOCISpec(sampleBundle())
	if s.OCIVersion == "" || s.Hostname != "wisp" || s.Root.Path != "/var/lib/rootfs/acme" || !s.Root.Readonly {
		t.Fatalf("core: %+v", s)
	}
	if !s.Process.NoNewPrivileges || len(s.Process.Capabilities.Bounding) != 0 || len(s.Process.Capabilities.Effective) != 0 {
		t.Fatalf("privileges: %+v", s.Process)
	}
	if s.Process.Cwd != "/" || s.Process.User.UID != 0 || s.Linux.CgroupsPath != "/wisp-command/tenant-acme" {
		t.Fatalf("cwd/user/cgroup: %+v %s", s.Process, s.Linux.CgroupsPath)
	}
	b := sampleBundle()
	b.Cwd = "/work"
	if BuildOCISpec(b).Process.Cwd != "/work" {
		t.Fatal("cwd not used")
	}
	if len(s.Linux.MaskedPaths) == 0 || len(s.Linux.ReadonlyPaths) == 0 {
		t.Fatal("masked/readonly paths missing")
	}
}

func TestBuildOCISpecNamespaces(t *testing.T) {
	s := BuildOCISpec(sampleBundle())
	for _, ns := range []string{"pid", "ipc", "uts", "mount", "cgroup", "network", "user"} {
		if !hasNS(s, ns) {
			t.Errorf("missing namespace %q", ns)
		}
	}
	if len(s.Linux.UIDMappings) != 1 || s.Linux.UIDMappings[0].HostID != 100000 || len(s.Linux.GIDMappings) != 1 {
		t.Fatalf("mappings: %+v %+v", s.Linux.UIDMappings, s.Linux.GIDMappings)
	}
	b := sampleBundle()
	b.Network = sandbox.NetworkHost
	b.UIDMap, b.GIDMap = nil, nil
	s = BuildOCISpec(b)
	if hasNS(s, "network") || hasNS(s, "user") || s.Linux.UIDMappings != nil {
		t.Fatalf("host network / no userns: %+v", s.Linux)
	}
}

func TestBuildOCISpecResources(t *testing.T) {
	r := BuildOCISpec(sampleBundle()).Linux.Resources
	if r == nil || r.Memory == nil || *r.Memory.Limit != 512<<20 || r.Pids == nil || r.Pids.Limit != 256 {
		t.Fatalf("memory/pids: %+v", r)
	}
	// 1500 millis * 100000 period / 1000 = 150000 quota
	if r.CPU == nil || *r.CPU.Quota != 150000 || *r.CPU.Period != CPUPeriod {
		t.Fatalf("cpu: %+v", r.CPU)
	}
	b := sampleBundle()
	b.Limits = sandbox.Limits{}
	if BuildOCISpec(b).Linux.Resources != nil {
		t.Fatal("no limits must omit resources")
	}
	b.Limits = sandbox.Limits{Pids: 1}
	if r := BuildOCISpec(b).Linux.Resources; r.Memory != nil || r.CPU != nil || r.Pids == nil {
		t.Fatalf("only pids: %+v", r)
	}
}

func TestBuildOCISpecMounts(t *testing.T) {
	s := BuildOCISpec(sampleBundle())
	for dest, want := range map[string]struct{ src, mode string }{
		"/cache": {"/host/cache/acme", "rw"}, "/ref": {"/host/ref", "ro"}, "/bin": {"/bin", "ro"}, "/usr": {"/usr", "ro"},
	} {
		m, ok := mountAt(s, dest)
		if !ok || m.Source != want.src || m.Type != "bind" || !slices.Contains(m.Options, want.mode) {
			t.Errorf("%s: %+v", dest, m)
		}
	}
	for _, pseudo := range []string{"/proc", "/dev", "/dev/pts", "/sys", "/tmp"} {
		if _, ok := mountAt(s, pseudo); !ok {
			t.Errorf("missing %s", pseudo)
		}
	}
	b := sampleBundle()
	b.Mounts, b.HostBinds = nil, nil
	if n := len(BuildOCISpec(b).Mounts); n != 7 {
		t.Fatalf("pseudo-filesystems only: %d mounts", n)
	}
}

func TestBuildOCISpecMarshals(t *testing.T) {
	data, err := json.Marshal(BuildOCISpec(sampleBundle()))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"ociVersion", "process", "root", "mounts", "linux"} {
		if _, ok := m[k]; !ok {
			t.Errorf("config.json lacks %s", k)
		}
	}
}

func TestBuildOCISpecSeccomp(t *testing.T) {
	if BuildOCISpec(sampleBundle()).Linux.Seccomp != nil {
		t.Fatal("seccomp without a filter")
	}
	b := sampleBundle()
	b.Seccomp, _ = seccomp.Resolve(seccomp.Default(), seccomp.Env{Arch: "amd64"})
	data, err := json.Marshal(BuildOCISpec(b))
	if err != nil {
		t.Fatal(err)
	}
	var m struct {
		Linux struct {
			Seccomp struct {
				DefaultAction string `json:"defaultAction"`
				Syscalls      []any  `json:"syscalls"`
			} `json:"seccomp"`
		} `json:"linux"`
	}
	if err := json.Unmarshal(data, &m); err != nil || m.Linux.Seccomp.DefaultAction != seccomp.ActErrno || len(m.Linux.Seccomp.Syscalls) == 0 {
		t.Fatalf("linux.seccomp %+v %v", m.Linux.Seccomp.DefaultAction, err)
	}
}
