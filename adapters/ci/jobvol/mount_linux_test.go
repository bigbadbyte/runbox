//go:build linux

package jobvol

import (
	"errors"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeSys replaces the mount syscalls; calls are recorded by name.
type fakeSys struct {
	calls  []string
	fail   map[string]error
	mounts map[string]bool // what isMountPoint reports
	attr   uint64
}

func withFakeSys(t *testing.T) *fakeSys {
	t.Helper()
	f := &fakeSys{fail: map[string]error{}, mounts: map[string]bool{}}
	om, ou, ot, os_, mv, ip := mount, unmount, openTree, mountSetattr, moveMount, isMountPoint
	t.Cleanup(func() { mount, unmount, openTree, mountSetattr, moveMount, isMountPoint = om, ou, ot, os_, mv, ip })
	mount = func(src, dst, _ string, flags uintptr, _ string) error {
		name := "bind"
		if flags == unix.MS_SHARED {
			name = "shared"
		}
		f.calls = append(f.calls, name+" "+dst)
		return f.fail[name]
	}
	unmount = func(dst string, _ int) error {
		f.calls = append(f.calls, "umount "+dst)
		delete(f.mounts, dst)
		return f.fail["umount"]
	}
	openTree = func(int, string, uint) (int, error) {
		f.calls = append(f.calls, "open_tree")
		if err := f.fail["open_tree"]; err != nil {
			return -1, err
		}
		return unix.Dup(0)
	}
	mountSetattr = func(_ int, _ string, _ uint, a *unix.MountAttr) error {
		f.calls = append(f.calls, "setattr")
		f.attr = a.Attr_set
		return f.fail["setattr"]
	}
	moveMount = func(int, string, int, string, int) error {
		f.calls = append(f.calls, "move")
		return f.fail["move"]
	}
	isMountPoint = func(p string) bool { return f.mounts[p] }
	return f
}

func TestEnsureShared(t *testing.T) {
	f := withFakeSys(t)
	m := HostMounter{}
	if err := m.EnsureShared("/s"); err != nil || strings.Join(f.calls, ",") != "bind /s,shared /s" {
		t.Fatalf("%q %v", f.calls, err)
	}
	f.calls, f.mounts["/s"] = nil, true
	if err := m.EnsureShared("/s"); err != nil || strings.Join(f.calls, ",") != "shared /s" {
		t.Fatalf("already mounted: %q %v", f.calls, err)
	}
	f.mounts["/s"], f.fail["bind"] = false, errors.New("eperm")
	if err := m.EnsureShared("/s"); err == nil {
		t.Fatal("bind failure")
	}
}

func TestAttachIDMapped(t *testing.T) {
	f := withFakeSys(t)
	m := HostMounter{}
	pid := os.Getpid()
	if err := m.AttachIDMapped("/src", "/dst", pid, true, true); err != nil {
		t.Fatal(err)
	}
	want := uint64(unix.MOUNT_ATTR_IDMAP | unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV | unix.MOUNT_ATTR_RDONLY | unix.MOUNT_ATTR_NOEXEC)
	if f.attr != want || strings.Join(f.calls, ",") != "open_tree,setattr,move" {
		t.Fatalf("%x %q", f.attr, f.calls)
	}
	if err := m.AttachIDMapped("/src", "/dst", pid, false, false); err != nil || f.attr&unix.MOUNT_ATTR_RDONLY != 0 {
		t.Fatalf("rw: %x %v", f.attr, err)
	}
	if err := m.AttachIDMapped("/src", "/dst", -5, false, false); err == nil {
		t.Fatal("bad pid")
	}
	for _, op := range []string{"move", "setattr", "open_tree"} {
		f.fail[op] = errors.New(op)
		if err := m.AttachIDMapped("/src", "/dst", pid, false, false); err == nil || !strings.Contains(err.Error(), op) {
			t.Fatalf("%s: %v", op, err)
		}
	}
}

func TestDetach(t *testing.T) {
	f := withFakeSys(t)
	m := HostMounter{}
	if err := m.Detach("/d"); err != nil || len(f.calls) != 0 {
		t.Fatalf("nothing mounted: %q %v", f.calls, err)
	}
	f.mounts["/d"] = true
	if err := m.Detach("/d"); err != nil || len(f.calls) != 1 {
		t.Fatalf("%q %v", f.calls, err)
	}
	f.mounts["/d"], f.fail["umount"] = true, unix.EBUSY
	if err := m.Detach("/d"); err == nil {
		t.Fatal("umount failure")
	}
}
