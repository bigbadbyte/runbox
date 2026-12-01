//go:build linux

package stage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeMounts stands in for mount(2): it records calls and keeps a
// mountinfo file listing the current mount points.
type fakeMounts struct {
	t      *testing.T
	info   string
	points map[string]bool
	calls  []string
	fail   map[string]error // "bind", "remount", "unmount"
}

func newFakeMounts(t *testing.T) *fakeMounts {
	f := &fakeMounts{t: t, info: filepath.Join(t.TempDir(), "mountinfo"), points: map[string]bool{}, fail: map[string]error{}}
	oldM, oldU, oldI := mount, unmount, MountInfo
	mount, unmount, MountInfo = f.mount, f.unmount, f.info
	t.Cleanup(func() { mount, unmount, MountInfo = oldM, oldU, oldI })
	f.write()
	return f
}

func (f *fakeMounts) write() {
	var b strings.Builder
	b.WriteString("22 1 0:21 / /proc rw - proc proc rw\n")
	for p := range f.points {
		fmt.Fprintf(&b, "40 22 8:1 / %s rw - ext4 /dev/sda1 rw\n", strings.ReplaceAll(p, " ", `\040`))
	}
	if err := os.WriteFile(f.info, []byte(b.String()), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeMounts) mount(_, dst, _ string, flags uintptr, _ string) error {
	kind := "remount"
	switch {
	case flags&unix.MS_PRIVATE != 0:
		kind = "private"
	case flags&unix.MS_REMOUNT == 0:
		kind = "bind"
	}
	f.calls = append(f.calls, fmt.Sprintf("%s %s %#x", kind, dst, flags))
	if err := f.fail[kind]; err != nil {
		return err
	}
	if kind == "bind" {
		f.points[dst] = true
		f.write()
	}
	return nil
}

func (f *fakeMounts) unmount(p string, _ int) error {
	f.calls = append(f.calls, "unmount "+p)
	if err := f.fail["unmount"]; err != nil {
		return err
	}
	delete(f.points, p)
	f.write()
	return nil
}

// Stage binds src at a path named by src and flags, remounts it with the
// flags and makes it private; a second call reuses it.
func TestStage(t *testing.T) {
	f := newFakeMounts(t)
	dir, src := filepath.Join(t.TempDir(), "stage"), t.TempDir()
	h := Host{Dir: dir}
	fl := Flags{ReadOnly: true, NoExec: true, NoSuid: true, NoDev: true}
	dst, err := h.Stage("default-shared", src, fl)
	if err != nil || dst != Path(dir, "default-shared", src, fl) || !strings.HasPrefix(filepath.Base(dst), "default-shared-") {
		t.Fatalf("%s %v", dst, err)
	}
	want := uintptr(unix.MS_BIND | unix.MS_REMOUNT | unix.MS_RDONLY | unix.MS_NOEXEC | unix.MS_NOSUID | unix.MS_NODEV)
	if len(f.calls) != 3 || f.calls[1] != fmt.Sprintf("remount %s %#x", dst, want) || !strings.HasPrefix(f.calls[2], "private") {
		t.Fatalf("calls %v", f.calls)
	}
	if st, err := os.Stat(dst); err != nil || !st.IsDir() {
		t.Fatalf("target: %v", err)
	}
	// already staged, but the fake bind isn't the same inode: re-staged
	if _, err := h.Stage("default-shared", src, fl); err != nil || f.calls[3] != "unmount "+dst {
		t.Fatalf("restage: %v %v", f.calls, err)
	}
	if Path(dir, "k", src, Flags{}) == Path(dir, "k", src, fl) {
		t.Fatal("flags must change the path")
	}
}

// A staged path that really is its source (same inode) is reused as is.
func TestStageReuse(t *testing.T) {
	f := newFakeMounts(t)
	dir, src := t.TempDir(), t.TempDir()
	dst := Path(dir, "k", src, Flags{NoExec: true})
	if err := os.Symlink(src, dst); err != nil {
		t.Fatal(err)
	}
	f.points[dst] = true
	f.write()
	if got, err := (Host{Dir: dir}).Stage("k", src, Flags{NoExec: true}); err != nil || got != dst || len(f.calls) != 0 {
		t.Fatalf("%s %v %v", got, err, f.calls)
	}
	if got, err := (Checker{Dir: dir}).Stage("k", src, Flags{NoExec: true}); err != nil || got != dst {
		t.Fatalf("checker: %s %v", got, err)
	}
}

// A file source gets a file target; errors name the step.
func TestStageErrors(t *testing.T) {
	f := newFakeMounts(t)
	dir := t.TempDir()
	h := Host{Dir: dir}
	if _, err := h.Stage("k", "/nonexistent/src", Flags{}); err == nil || !strings.Contains(err.Error(), "volume source") {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "sock")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.fail["bind"] = errors.New("EPERM")
	if _, err := h.Stage("k", file, Flags{NoExec: true}); err == nil || !strings.Contains(err.Error(), "bind") {
		t.Fatal(err)
	}
	if st, err := os.Stat(Path(dir, "k", file, Flags{NoExec: true})); err != nil || st.IsDir() {
		t.Fatalf("file target: %v", err)
	}
	delete(f.fail, "bind")
	f.fail["remount"] = errors.New("EPERM")
	if _, err := h.Stage("k", file, Flags{NoExec: true}); err == nil || !strings.Contains(err.Error(), "apply flags") {
		t.Fatal(err)
	}
	delete(f.fail, "remount")
	f.fail["unmount"] = errors.New("EBUSY")
	f.points[Path(dir, "k", file, Flags{NoExec: true})] = true
	f.write()
	if _, err := h.Stage("k", file, Flags{NoExec: true}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatal(err)
	}
	if _, err := (Host{Dir: file + "/x"}).Stage("k", file, Flags{}); err == nil {
		t.Fatal("dir under a file")
	}
	if err := makeMountTarget(filepath.Join(file, "x"), false); err == nil {
		t.Fatal("file under a file")
	}
}

// Checker never mounts: missing or replaced staging mounts are errors.
func TestChecker(t *testing.T) {
	f := newFakeMounts(t)
	dir, src := t.TempDir(), t.TempDir()
	c := Checker{Dir: dir}
	if _, err := c.Stage("k", src, Flags{}); err == nil || !strings.Contains(err.Error(), "-setup-network") {
		t.Fatal(err)
	}
	dst := Path(dir, "k", src, Flags{})
	if err := os.Mkdir(dst, 0o700); err != nil {
		t.Fatal(err)
	}
	f.points[dst] = true
	f.write()
	if _, err := c.Stage("k", src, Flags{}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatal(err)
	}
	// a source we can't stat (0700 parent): the mount is trusted
	if err := os.Remove(dst); err != nil {
		t.Fatal(err)
	}
	if got, err := c.Stage("k", src, Flags{}); err != nil || got != dst {
		t.Fatalf("unreadable: %s %v", got, err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("checker mounted: %v", f.calls)
	}
}

// Unstage removes a key's leftover targets (unmounting mounted ones);
// other keys stay; absent is no error; failures are reported.
func TestUnstage(t *testing.T) {
	f := newFakeMounts(t)
	d := t.TempDir()
	for _, n := range []string{"clone-data-r1-aaaa", "clone-data-r1-bbbb", "clone-data-r2-cccc"} {
		if err := os.Mkdir(filepath.Join(d, n), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.points[filepath.Join(d, "clone-data-r1-aaaa")] = true
	f.write()
	h := Host{Dir: d}
	if err := h.Unstage("clone-data-r1"); err != nil {
		t.Fatal(err)
	}
	left, _ := filepath.Glob(filepath.Join(d, "*"))
	if len(left) != 1 || filepath.Base(left[0]) != "clone-data-r2-cccc" {
		t.Fatalf("left %v", left)
	}
	if err := h.Unstage("nothing"); err != nil {
		t.Fatal(err)
	}
	f.points[left[0]] = true
	f.write()
	f.fail["unmount"] = errors.New("EBUSY")
	if err := h.Unstage("clone-data-r2"); err == nil {
		t.Fatal("unmount failure hidden")
	}
	delete(f.fail, "unmount")
	if err := os.WriteFile(filepath.Join(left[0], "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Unstage("clone-data-r2"); err == nil {
		t.Fatal("remove failure hidden")
	}
}

// Mount points with escaped names are found; an unreadable table is none.
func TestIsMountPoint(t *testing.T) {
	f := newFakeMounts(t)
	f.points["/a dir"] = true
	f.write()
	if !IsMountPoint("/a dir/") || IsMountPoint("/b") || !IsMountPoint("/proc") {
		t.Fatal("lookup")
	}
	MountInfo = "/nonexistent"
	if IsMountPoint("/proc") {
		t.Fatal("unreadable table")
	}
}

// Fake records keys, sources and flags, or fails.
func TestFake(t *testing.T) {
	f := &Fake{}
	if p, err := f.Stage("k", "/src", Flags{NoDev: true}); err != nil || p != "/stage/k" || !f.Flags[p].NoDev || f.Calls[0] != "k=/src" {
		t.Fatalf("%s %v %+v", p, err, f)
	}
	f.Err = errors.New("x")
	if _, err := f.Stage("k", "/src", Flags{}); err == nil {
		t.Fatal("no error")
	}
}
