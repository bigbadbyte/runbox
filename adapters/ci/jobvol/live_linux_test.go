//go:build linux

package jobvol

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// TestLiveAttach does a real per-job attach: a slot is prepared, a
// "runner" (a child in its own user and mount namespace, like a container)
// starts and sees it, then the key directory is attached ID-mapped and
// must show up inside the child, owned by the runner's uid there; release
// detaches it. Root only, and only where WISP_DISPOSABLE_TEST_ENV=1 (a
// throwaway container): it mounts.
func TestLiveAttach(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("WISP_DISPOSABLE_TEST_ENV") != "1" {
		t.Skip("needs root in a disposable container")
	}
	base := t.TempDir()
	// tmpfs: idmappable, and not an overlay
	if err := unix.Mount("tmpfs", base, "tmpfs", 0, "mode=0755"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Unmount(base, unix.MNT_DETACH) })
	set := Set{Vols: []Volume{{Kind: KindRepo, Base: base, Mount: "/mnt/repo"}}, M: HostMounter{}}
	const runner = "gha-0123abcd"
	if err := set.Prepare(runner); err != nil {
		t.Fatal(err)
	}
	child := startRunner(t)
	pid := child.Process.Pid
	slot := SlotDir(base, runner)
	inside := filepath.Join("/proc", strconv.Itoa(pid), "root", slot)
	if ents, err := os.ReadDir(inside); err != nil || len(ents) != 0 {
		t.Fatalf("slot inside before attach: %v %v", ents, err)
	}
	dir, err := set.Attach(runner, KindRepo, []string{"Acme", "App"}, pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Chown(filepath.Join(dir, "marker"), RunnerUID, RunnerGID)
	// seen from here through the runner's mount namespace: on-disk 1001 is
	// runner uid 1001, i.e. hostID+1001 here
	var st unix.Stat_t
	if err := unix.Stat(filepath.Join(inside, "marker"), &st); err != nil || st.Uid != hostID+RunnerUID || st.Size != 2 {
		t.Fatalf("inside the runner: uid %d size %d %v", st.Uid, st.Size, err)
	}
	if names, err := set.Slots(); err != nil || len(names) != 1 || names[0] != runner {
		t.Fatalf("slots %q %v", names, err)
	}
	if err := set.Release(runner); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(slot); !os.IsNotExist(err) {
		t.Fatalf("slot left: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "marker")); err != nil {
		t.Fatalf("data lost on release: %v", err)
	}
}

// hostID is where the fake runner's uid 0 lies (inside sysbox's 65536 ids).
const hostID = 20000

// startRunner starts a process in a new user namespace (runner uid 0 =
// hostID, 20000 ids) and mount namespace, like a userns container.
// Its copy of the shared slot mount receives later mounts (slave).
func startRunner(t *testing.T) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "60")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: hostID, Size: 20000}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: hostID, Size: 20000}},
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	time.Sleep(100 * time.Millisecond)
	return cmd
}
