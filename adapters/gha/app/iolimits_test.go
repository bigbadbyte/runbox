package app

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

func TestIOLimits(t *testing.T) {
	m := config.ResourceMax{IOReadMBps: 2, IOWriteMBps: 3, IOReadIOPS: 100, IOWriteIOPS: 200}
	want := sandbox.IOLimits{Device: "8:0", ReadBps: 2 << 20, WriteBps: 3 << 20, ReadIOPS: 100, WriteIOPS: 200}
	if got := IOLimits(m, "8:0"); got != want {
		t.Fatalf("got %+v", got)
	}
	if !IOLimited(config.ResourceMax{IOWriteIOPS: 1}) || IOLimited(config.ResourceMax{}) {
		t.Fatal("IOLimited")
	}
}

// fakeSys points the sysfs paths at a temp dir for the test.
func fakeSys(t *testing.T) (devBlock, classBlock string) {
	t.Helper()
	root := t.TempDir()
	devBlock, classBlock = filepath.Join(root, "dev"), filepath.Join(root, "class")
	for _, d := range []string{devBlock, classBlock} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	oldD, oldC := SysDevBlock, SysClassBlock
	SysDevBlock, SysClassBlock = devBlock, classBlock
	t.Cleanup(func() { SysDevBlock, SysClassBlock = oldD, oldC })
	return devBlock, classBlock
}

func majminOf(t *testing.T, p string) string {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(p, &st); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%d:%d", unix.Major(uint64(st.Dev)), unix.Minor(uint64(st.Dev))) //nolint:unconvert // int on some platforms
}

// A partition resolves to its whole disk through sysfs; anything sysfs
// can't resolve keeps the path's own device.
func TestIODevice(t *testing.T) {
	dir := t.TempDir()
	own := majminOf(t, dir)
	devBlock, classBlock := fakeSys(t)
	if got, err := IODevice(dir); err != nil || got != own {
		t.Fatalf("whole disk: %q %v", got, err)
	}
	part := filepath.Join(t.TempDir(), "devices", "sdz", "sdz1")
	if err := os.MkdirAll(part, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(part, "partition"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(part, filepath.Join(devBlock, own)); err != nil {
		t.Fatal(err)
	}
	if got, err := IODevice(dir); err != nil || got != own {
		t.Fatalf("disk without sysfs dev: %q %v", got, err)
	}
	if err := os.MkdirAll(filepath.Join(classBlock, "sdz"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(classBlock, "sdz", "dev"), []byte("259:0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := IODevice(dir); err != nil || got != "259:0" {
		t.Fatalf("partition: %q %v", got, err)
	}
	if _, err := IODevice(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing path accepted")
	}
}

// A partition marker without a readable link keeps the path's device.
func TestIODeviceNoLink(t *testing.T) {
	dir := t.TempDir()
	own := majminOf(t, dir)
	devBlock, _ := fakeSys(t)
	if err := os.MkdirAll(filepath.Join(devBlock, own), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(devBlock, own, "partition"), []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := IODevice(dir); err != nil || got != own {
		t.Fatalf("got %q %v", got, err)
	}
}

// With a device, prepare sets the IO limits; without one, none.
func TestPrepareIOLimits(t *testing.T) {
	c := admCfg(t, "runner: {resources: {max: {ioReadMBps: 10, ioWriteIOPS: 50}}}\n")
	var s sandbox.Spec
	if err := HubConfig(c, nil, Runtimes[0], RunnerHost{IODev: "8:0"}).Profiles[Profile].Prepare(bg, hub.Resolved{}, &s); err != nil {
		t.Fatal(err)
	}
	if want := (sandbox.IOLimits{Device: "8:0", ReadBps: 10 << 20, WriteIOPS: 50}); s.Limits.IO != want {
		t.Fatalf("io %+v", s.Limits.IO)
	}
	s = sandbox.Spec{}
	if err := HubConfig(c, nil, Runtimes[0], RunnerHost{}).Profiles[Profile].Prepare(bg, hub.Resolved{}, &s); err != nil || s.Limits.IO.Set() {
		t.Fatalf("no device: %+v %v", s.Limits.IO, err)
	}
}
