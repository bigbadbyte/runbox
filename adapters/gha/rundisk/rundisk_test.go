package rundisk

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
)

const runner = "gha-0123abcd"

// fakeRoot replaces the root operations: ensure makes the mount directory
// (as a mounted image would), remove records.
type fakeRoot struct {
	ensured, removed []diskimg.Image
	ensureErr        error
	chowned          []string
	chownErr         error
}

func install(t *testing.T) *fakeRoot {
	t.Helper()
	f := &fakeRoot{}
	oc, oe, or := chown, ensure, remove
	t.Cleanup(func() { chown, ensure, remove = oc, oe, or })
	ensure = func(x diskimg.Exec, im diskimg.Image) (string, error) {
		if x == nil {
			t.Error("no exec")
		}
		f.ensured = append(f.ensured, im)
		if f.ensureErr != nil {
			return "", f.ensureErr
		}
		return "created", os.MkdirAll(im.Mount, 0o755)
	}
	remove = func(_ diskimg.Exec, im diskimg.Image) error { f.removed = append(f.removed, im); return nil }
	chown = func(p string, uid, gid int) error {
		if uid != RunnerUID || gid != RunnerGID {
			t.Errorf("chown %s to %d:%d", p, uid, gid)
		}
		f.chowned = append(f.chowned, p)
		return f.chownErr
	}
	return f
}

func cfg(t *testing.T, extra string) *config.Config {
	t.Helper()
	c, err := config.Parse([]byte("url: https://github.com/acme\ntoken: t\nmaxRunners: 2\n" + extra))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFromConfig(t *testing.T) {
	if d := FromConfig(cfg(t, ""), "/var/lib/x"); d.On() {
		t.Fatalf("no cap: %+v", d)
	}
	d := FromConfig(cfg(t, "runner: {resources: {max: {diskMB: 2048}}}\n"), "/var/lib/x")
	if !d.On() || d.Root != "/var/lib/x/disks" || d.SizeMB != 2048 {
		t.Fatalf("%+v", d)
	}
}

func TestPrepareRelease(t *testing.T) {
	f := install(t)
	root := t.TempDir()
	d := Images{Root: root, SizeMB: 1024}
	if err := d.Prepare(runner); err != nil {
		t.Fatal(err)
	}
	want := diskimg.Image{File: filepath.Join(root, runner+".img"), Mount: filepath.Join(root, runner), SizeMB: 1024}
	if len(f.ensured) != 1 || f.ensured[0] != want {
		t.Fatalf("ensured %+v", f.ensured)
	}
	for dir, mode := range map[string]os.FileMode{DockerDir(root, runner): 0o710, WorkDir(root, runner): 0o755} {
		st, err := os.Stat(dir)
		if err != nil || st.Mode().Perm() != mode&^umask() {
			t.Fatalf("%s: %v %v", dir, st, err)
		}
	}
	if !slices.Equal(f.chowned, []string{WorkDir(root, runner)}) {
		t.Fatalf("chowned %v", f.chowned)
	}
	if err := d.Release(runner); err != nil || len(f.removed) != 1 || f.removed[0] != want {
		t.Fatalf("release: %v %+v", err, f.removed)
	}
}

func umask() os.FileMode {
	dir, _ := os.MkdirTemp("", "umask")
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "x")
	_ = os.Mkdir(p, 0o777)
	st, _ := os.Stat(p)
	return 0o777 &^ st.Mode().Perm()
}

func TestPrepareErrors(t *testing.T) {
	f := install(t)
	root := t.TempDir()
	d := Images{Root: root, SizeMB: 1024, X: func(string, ...string) (string, error) { return "", nil }}
	f.ensureErr = errors.New("no loop")
	if err := d.Prepare(runner); !errors.Is(err, f.ensureErr) {
		t.Fatalf("ensure: %v", err)
	}
	f.ensureErr = nil
	f.chownErr = errors.New("eperm")
	if err := d.Prepare(runner); !errors.Is(err, f.chownErr) {
		t.Fatalf("chown: %v", err)
	}
	f.chownErr = nil
	// a file where the mount would be: the subdirectories can't be made
	blocked := "gha-ffffffff"
	if err := os.WriteFile(filepath.Join(root, blocked), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ensure = func(diskimg.Exec, diskimg.Image) (string, error) { return "kept", nil }
	if err := d.Prepare(blocked); err == nil {
		t.Fatal("docker dir under a file")
	}
	if err := os.MkdirAll(DockerDir(root, "gha-eeeeeeee"), 0o710); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(WorkDir(root, "gha-eeeeeeee"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Prepare("gha-eeeeeeee"); err == nil {
		t.Fatal("work dir is a file")
	}
}

func TestDisks(t *testing.T) {
	root := t.TempDir()
	d := Images{Root: filepath.Join(root, "missing")}
	if n, err := d.Disks(); err != nil || n != nil {
		t.Fatalf("missing root: %v %v", n, err)
	}
	d.Root = root
	for _, n := range []string{runner + ".img", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(root, n), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(root, "dir.img"), 0o700); err != nil {
		t.Fatal(err)
	}
	if n, err := d.Disks(); err != nil || !slices.Equal(n, []string{runner}) {
		t.Fatalf("%v %v", n, err)
	}
	d.Root = filepath.Join(root, runner+".img")
	if _, err := d.Disks(); err == nil {
		t.Fatal("unreadable root")
	}
}

func TestMountsAndExec(t *testing.T) {
	if Mounts("", runner) != nil {
		t.Fatal("no root, no mounts")
	}
	got := Mounts("/s/disks", runner)
	want := []sandbox.Mount{
		{Source: "/s/disks/" + runner + "/docker", Target: "/var/lib/docker"},
		{Source: "/s/disks/" + runner + "/work", Target: "/home/runner/_work"},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	if (Images{}).exec() == nil {
		t.Fatal("default exec")
	}
}
