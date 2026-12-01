//go:build linux

package diskimg

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeSys replaces the syscall seam: every open yields a scratch file (no
// real device is touched), failing for names in failOpen.
type fakeSys struct {
	opened   []string
	failOpen map[string]bool
	free     []int   // LOOP_CTL_GET_FREE results, in order
	freeErr  error   // LOOP_CTL_GET_FREE error
	config   []error // loopConfigure results, in order
	mountErr error
	mounts   []string
	unmount  []error // sysUnmountCall results, in order
	fsType   int64
	statErr  error
	getErr   error
	setFlags int
}

func installFake(t *testing.T) *fakeSys {
	t.Helper()
	f := &fakeSys{failOpen: map[string]bool{}}
	scratch := filepath.Join(t.TempDir(), "scratch")
	if err := os.WriteFile(scratch, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o := [...]any{sysOpen, ioctlRetInt, loopConfigure, sysMount, sysUnmountCall, ioctlSetInt, ioctlGetInt, ioctlSetPtrInt, fstatfs}
	t.Cleanup(func() {
		sysOpen = o[0].(func(string, int, os.FileMode) (*os.File, error))
		ioctlRetInt = o[1].(func(int, uint) (int, error))
		loopConfigure = o[2].(func(int, *unix.LoopConfig) error)
		sysMount = o[3].(func(string, string, string, uintptr, string) error)
		sysUnmountCall = o[4].(func(string, int) error)
		ioctlSetInt = o[5].(func(int, uint, int) error)
		ioctlGetInt = o[6].(func(int, uint) (int, error))
		ioctlSetPtrInt = o[7].(func(int, uint, int) error)
		fstatfs = o[8].(func(int, *unix.Statfs_t) error)
	})
	sysOpen = func(name string, _ int, _ os.FileMode) (*os.File, error) {
		f.opened = append(f.opened, name)
		if f.failOpen[name] {
			return nil, errors.New("open refused")
		}
		return os.Open(scratch)
	}
	ioctlRetInt = func(int, uint) (int, error) {
		if f.freeErr != nil {
			return 0, f.freeErr
		}
		n := f.free[0]
		f.free = f.free[1:]
		return n, nil
	}
	loopConfigure = func(int, *unix.LoopConfig) error {
		err := f.config[0]
		f.config = f.config[1:]
		return err
	}
	sysMount = func(dev, dir, _ string, _ uintptr, _ string) error {
		f.mounts = append(f.mounts, dev+" "+dir)
		return f.mountErr
	}
	sysUnmountCall = func(string, int) error {
		err := f.unmount[0]
		f.unmount = f.unmount[1:]
		return err
	}
	ioctlSetInt = func(int, uint, int) error { return nil }
	fstatfs = func(_ int, st *unix.Statfs_t) error { st.Type = f.fsType; return f.statErr }
	ioctlGetInt = func(int, uint) (int, error) { return 1, f.getErr }
	ioctlSetPtrInt = func(_ int, _ uint, v int) error { f.setFlags = v; return nil }
	return f
}

func TestSysMountLoopRetriesBusy(t *testing.T) {
	f := installFake(t)
	f.free, f.config = []int{3, 4}, []error{unix.EBUSY, nil}
	if err := sysMountLoop("/img", "/mnt", FS{Name: "ext4"}, false); err != nil {
		t.Fatal(err)
	}
	if len(f.mounts) != 1 || f.mounts[0] != "/dev/loop4 /mnt" {
		t.Fatalf("mounts %v", f.mounts)
	}
}

func TestSysMountLoopErrors(t *testing.T) {
	cases := []struct {
		name, want string
		set        func(*fakeSys)
	}{
		{"control", "open /dev/loop-control", func(f *fakeSys) { f.failOpen["/dev/loop-control"] = true }},
		{"image", "open refused", func(f *fakeSys) { f.failOpen["/img"] = true }},
		{"free", "get free loop device", func(f *fakeSys) { f.freeErr = unix.ENOSPC }},
		{"device", "open /dev/loop2", func(f *fakeSys) { f.free = []int{2}; f.failOpen["/dev/loop2"] = true }},
		{"configure", "configure /dev/loop2", func(f *fakeSys) { f.free, f.config = []int{2}, []error{unix.EINVAL} }},
		{"mount", "mount /dev/loop2 on /mnt", func(f *fakeSys) {
			f.free, f.config, f.mountErr = []int{2}, []error{nil}, unix.EINVAL
		}},
		{"exhausted", "no free loop device for /img", func(f *fakeSys) {
			f.free = []int{1, 2, 3, 4, 5}
			f.config = []error{unix.EBUSY, unix.EBUSY, unix.EBUSY, unix.EBUSY, unix.EBUSY}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := installFake(t)
			c.set(f)
			err := sysMountLoop("/img", "/mnt", FS{Name: "ext4"}, true)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestSysUnmountFallsBackToDetach(t *testing.T) {
	f := installFake(t)
	f.unmount = []error{unix.EBUSY, nil}
	if err := sysUnmount("/mnt"); err != nil {
		t.Fatal(err)
	}
	f.unmount = []error{nil}
	if err := sysUnmount("/mnt"); err != nil {
		t.Fatal(err)
	}
	f.unmount = []error{unix.EBUSY, unix.EINVAL}
	if err := sysUnmount("/mnt"); err == nil || !strings.Contains(err.Error(), "unmount /mnt") {
		t.Fatalf("err = %v", err)
	}
}

func TestSysSetLoopDirectIO(t *testing.T) {
	f := installFake(t)
	if err := sysSetLoopDirectIO("/dev/loop1"); err != nil {
		t.Fatal(err)
	}
	f.failOpen["/dev/loop1"] = true
	if err := sysSetLoopDirectIO("/dev/loop1"); err == nil {
		t.Fatal("open error not returned")
	}
}

func TestSysNoCOW(t *testing.T) {
	f := installFake(t)
	file := filepath.Join(t.TempDir(), "img")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sysNoCOW(file); err != nil || f.setFlags != 0 {
		t.Fatalf("non-btrfs: %v flags %#x", err, f.setFlags)
	}
	f.fsType = unix.BTRFS_SUPER_MAGIC
	if err := sysNoCOW(file); err != nil || f.setFlags != 1|fsNoCOWFl {
		t.Fatalf("btrfs: %v flags %#x", err, f.setFlags)
	}
	f.getErr = unix.ENOTTY
	if err := sysNoCOW(file); !errors.Is(err, unix.ENOTTY) {
		t.Fatalf("get flags: %v", err)
	}
	if err := sysNoCOW(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("missing file accepted")
	}
}

func TestSysRefreshCapacityOpenError(t *testing.T) {
	f := installFake(t)
	f.failOpen["/dev/loop1"] = true
	if err := sysRefreshCapacity("/dev/loop1"); err == nil {
		t.Fatal("open error not returned")
	}
}
