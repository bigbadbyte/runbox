package resources

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

// hostFixture: cgroup + proc + docker dirs under one temp root.
func hostFixture(t *testing.T) (*Host, string) {
	t.Helper()
	root := t.TempDir()
	h := &Host{Cgroups: &Reader{Root: filepath.Join(root, "cg")}, SysboxDocker: filepath.Join(root, "sysbox"),
		DockerContainers: filepath.Join(root, "containers"), DockerVolumes: filepath.Join(root, "volumes"), Proc: filepath.Join(root, "proc")}
	return h, root
}

func write(t *testing.T, p, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// Sysbox's dir wins; the upperdir comes from the init's mountinfo.
func TestHostSysboxAndUpper(t *testing.T) {
	h, root := hostFixture(t)
	upper := filepath.Join(root, "upper")
	write(t, filepath.Join(upper, "f"), "x")
	write(t, filepath.Join(h.SysboxDocker, "c1", "containers", ".keep"), "")
	write(t, filepath.Join(h.Cgroups.Root, "system.slice", "docker-c1.scope", "init.scope", "cgroup.procs"), "42\n43\n")
	write(t, filepath.Join(h.Proc, "42", "mountinfo"),
		"1 0 0:1 / /proc rw - proc proc rw\n2 0 0:2 / / rw - overlay overlay rw,lowerdir=/l,upperdir="+upper+",workdir=/w\n")
	want := []DiskDir{{Mount: "/var/lib/docker", Path: filepath.Join(h.SysboxDocker, "c1")}, {Mount: "/", Path: upper}}
	if got := h.DiskDirs("c1"); !reflect.DeepEqual(got, want) {
		t.Fatalf("dirs %+v", got)
	}
	if got := h.DockerDir("c1"); got != want[0].Path {
		t.Fatalf("docker dir %s", got)
	}
	if u := h.DiskUsage("c1"); u["/"] <= 0 || len(u) != 2 {
		t.Fatalf("usage %v", u)
	}
	if ns, err := h.Nested("c1"); err != nil || len(ns) != 0 {
		t.Fatalf("nested %v %v", ns, err)
	}
}

// Without Sysbox: a bind's source, else a local volume's data dir; no
// cgroup or a broken pid gives no upperdir.
func TestHostMountSource(t *testing.T) {
	h, root := hostFixture(t)
	bind := filepath.Join(root, "disk", "docker")
	_ = os.MkdirAll(bind, 0o755)
	write(t, filepath.Join(h.DockerContainers, "c2", "config.v2.json"),
		`{"Name":"/sandbox-gha.x","MountPoints":{"/tmp":{"Source":"/nope","Destination":"/tmp"},"/var/lib/docker":{"Source":"`+bind+`","Destination":"/var/lib/docker"}}}`)
	if h.Name("c2") != "sandbox-gha.x" || h.Name("nope") != "" {
		t.Fatalf("name %q", h.Name("c2"))
	}
	if got := h.DockerDir("c2"); got != bind {
		t.Fatalf("bind: %q", got)
	}
	vol := filepath.Join(h.DockerVolumes, "v3", "_data")
	_ = os.MkdirAll(vol, 0o755)
	write(t, filepath.Join(h.DockerContainers, "c3", "config.v2.json"),
		`{"MountPoints":{"/var/lib/docker":{"Destination":"/var/lib/docker","Type":"volume","Name":"v3"}}}`)
	if got := h.DockerDir("c3"); got != vol {
		t.Fatalf("volume: %q", got)
	}
	write(t, filepath.Join(h.DockerContainers, "c4", "config.v2.json"), `{`)
	write(t, filepath.Join(h.Cgroups.Root, "system.slice", "docker-c4.scope", "cgroup.procs"), "nan\n")
	if got := h.DiskDirs("c4"); len(got) != 0 {
		t.Fatalf("bad config: %+v", got)
	}
	write(t, filepath.Join(h.Cgroups.Root, "system.slice", "docker-c5.scope", "cgroup.procs"), "7\n")
	if got := h.DiskDirs("c5"); len(got) != 0 {
		t.Fatalf("no mountinfo: %+v", got)
	}
	if ns, err := h.Nested("none"); ns != nil || err != nil {
		t.Fatalf("no docker dir: %v %v", ns, err)
	}
	if NewHost(NewReader()).SysboxDocker != "/var/lib/sysbox/docker" {
		t.Fatal("host paths")
	}
}
