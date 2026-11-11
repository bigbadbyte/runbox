//go:build linux

package diskimg

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSysLoopDevOf(t *testing.T) {
	setup(t)
	mi := strings.Join([]string{
		"36 35 98:0 / /srv/other rw - ext4 /dev/loop1 rw",
		"37 35 98:0 / /srv/plain rw shared:1 - ext4 /dev/sda1 rw",
		"38 35 98:0 / /srv/img rw shared:2 - ext4 /dev/loop7 rw",
		"garbage",
	}, "\n")
	if err := os.WriteFile(mountsFile, []byte(mi), 0o644); err != nil {
		t.Fatal(err)
	}
	if dev, err := sysLoopDevOf("/srv/img"); err != nil || dev != "/dev/loop7" {
		t.Fatalf("got %q %v", dev, err)
	}
	if _, err := sysLoopDevOf("/srv/plain"); err == nil {
		t.Fatal("non-loop source accepted as a loop device")
	}
	if _, err := sysLoopDevOf("/srv/none"); err == nil || !strings.Contains(err.Error(), "no loop device mounted on /srv/none") {
		t.Fatalf("err = %v", err)
	}
	mountsFile = filepath.Join(t.TempDir(), "missing")
	if _, err := sysLoopDevOf("/srv/img"); err == nil {
		t.Fatal("unreadable mountinfo not reported")
	}
}

// The syscall helpers need CAP_SYS_ADMIN; unprivileged they must fail cleanly
// (and never touch a real device).
func TestSysHelpersFailUnprivileged(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("would perform real mounts as root")
	}
	dir := t.TempDir()
	if err := sysUnmount(dir); err == nil || !strings.Contains(err.Error(), "unmount "+dir) {
		t.Fatalf("sysUnmount: %v", err)
	}
	if err := sysRefreshCapacity(filepath.Join(dir, "nope")); err == nil {
		t.Fatal("sysRefreshCapacity on a missing device succeeded")
	}
	reg := filepath.Join(dir, "regular")
	if err := os.WriteFile(reg, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sysRefreshCapacity(reg); err == nil {
		t.Fatal("LOOP_SET_CAPACITY on a regular file succeeded")
	}
	if f, err := os.OpenFile("/dev/loop-control", os.O_RDWR, 0); err == nil {
		f.Close()
		t.Log("loop-control is accessible: skipping sysMountLoop (would allocate a real loop device)")
		return
	}
	if err := sysMountLoop(reg, dir, true); err == nil || !strings.Contains(err.Error(), "/dev/loop-control") {
		t.Fatalf("sysMountLoop: %v", err)
	}
}

func TestSystem(t *testing.T) {
	out, err := System("sh", "-c", "printf hello")
	if err != nil || out != "hello" {
		t.Fatalf("%q %v", out, err)
	}
	out, err = System("sh", "-c", "echo oops; exit 3")
	if err == nil || out != "oops\n" || !strings.Contains(err.Error(), "sh -c echo oops; exit 3") || !strings.Contains(err.Error(), ": oops") {
		t.Fatalf("%q %v", out, err)
	}
}
