package safefs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/testenv"
)

func withMountInfo(t *testing.T, lines ...string) {
	t.Helper()
	f := filepath.Join(t.TempDir(), "mountinfo")
	if err := os.WriteFile(f, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := seams.MountInfoPath
	seams.MountInfoPath = f
	t.Cleanup(func() { seams.MountInfoPath = old })
}

const rootMount = "29 1 8:1 / / rw - ext4 /dev/sda1 rw"

// mkTree builds a sandbox-named tree under t.TempDir() and returns a guard
// that allows removing it (and nothing else).
func mkTree(t *testing.T) (Guard, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "sbx-test")
	for _, d := range []string{"bin", "usr/lib", "tmp"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"bin/ls", "usr/lib/libc.so"} {
		if err := os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return Guard{Bases: []string{base}, Prefix: "sbx-"}, root
}

// Regression (2026-10-29): cleanup must never delete through a live mount.
func TestRemoveRefusesWhileMounted(t *testing.T) {
	g, root := mkTree(t)
	withMountInfo(t, rootMount, "1767 29 8:1 /usr/bin "+filepath.Join(root, "bin")+" rw shared:1 - ext4 /dev/sda1 rw")
	if err := g.RemoveTree(root); err == nil || !strings.Contains(err.Error(), "still mounted") {
		t.Fatalf("want refusal while a bind mount is live, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "bin", "ls")); err != nil {
		t.Fatalf("nothing may be deleted when refusing: %v", err)
	}
	if err := g.Teardown(root); err == nil {
		t.Fatal("teardown must fail (and leave the dir) when it cannot unmount")
	}
	if _, err := os.Stat(filepath.Join(root, "bin", "ls")); err != nil {
		t.Fatalf("teardown deleted files despite a live mount: %v", err)
	}
}

func TestRemoveDeletesPlainTree(t *testing.T) {
	g, root := mkTree(t)
	withMountInfo(t, rootMount)
	if err := g.Teardown(root); err != nil {
		t.Fatalf("teardown: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("tree not removed: %v", err)
	}
	if err := g.RemoveTree(root); err != nil {
		t.Fatalf("missing root must not be an error: %v", err)
	}
}

// Symlinks are removed, never followed — a link to a host dir must not empty it.
func TestRemoveDoesNotFollowSymlinks(t *testing.T) {
	g, root := mkTree(t)
	outside := t.TempDir()
	keep := filepath.Join(outside, "precious")
	if err := os.WriteFile(keep, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "bin", "escape")); err != nil {
		t.Fatal(err)
	}
	withMountInfo(t, rootMount)
	if err := g.RemoveTree(root); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("symlink target was deleted: %v", err)
	}
}

func TestRemoveFailsClosedOnUnreadableMountTable(t *testing.T) {
	g, root := mkTree(t)
	old := seams.MountInfoPath
	seams.MountInfoPath = filepath.Join(t.TempDir(), "missing")
	t.Cleanup(func() { seams.MountInfoPath = old })
	if err := g.RemoveTree(root); err == nil {
		t.Fatal("remove must refuse when the mount table is unreadable")
	}
	if err := g.Teardown(root); err == nil || !strings.Contains(err.Error(), "left in place") {
		t.Fatalf("teardown must refuse: %v", err)
	}
	if err := UnmountAll(root); err == nil {
		t.Fatal("UnmountAll must report an unreadable mount table")
	}
	if _, err := os.Stat(filepath.Join(root, "bin", "ls")); err != nil {
		t.Fatalf("files deleted: %v", err)
	}
}

// Dangerous paths are tested ONLY against the pure validator, never against a
// function that deletes. (2026-10-30: a mutation test passed "/" to the real
// remover as root and erased the host.)
func TestValidateRefusesDangerousPaths(t *testing.T) {
	tmp := os.TempDir()
	g := Guard{Bases: []string{tmp, "/", "relative"}, Prefix: "wisp-"}
	for _, p := range []string{
		"/", ".", "", "relative/wisp-x", "/root", "/var", "/usr/bin", "/home/claude",
		tmp, tmp + "/notwisp", tmp + "/wisp-x/../..", "/var/wisp-x", "/wisp-x",
	} {
		if err := g.Validate(p); err == nil {
			t.Errorf("must refuse %q", p)
		}
	}
	for _, ok := range []string{filepath.Join(tmp, "wisp-cmd-20261030-abcd"), filepath.Join(tmp, "wisp-oci-acme-1") + "/"} {
		if err := g.Validate(ok); err != nil {
			t.Errorf("%q must be allowed: %v", ok, err)
		}
	}
	if err := (Guard{Bases: []string{tmp}}).Validate(filepath.Join(tmp, "x")); err == nil {
		t.Error("a guard without a prefix must refuse everything")
	}
}

func TestMountsUnderMatchesPrefixAndEscapes(t *testing.T) {
	withMountInfo(t,
		`36 1 0:30 / /tmp/jail rw - tmpfs tmpfs rw`,
		`37 36 8:1 /usr /tmp/jail/usr ro - ext4 /dev/sda1 rw`,
		`38 1 8:1 / /tmp/jail2 rw - ext4 /dev/sda1 rw`,
		`39 36 8:1 /x /tmp/jail/with\040space rw - ext4 /dev/sda1 rw`,
		`40 36 8:1 /x /tmp/jail/bad\9zz rw - ext4 /dev/sda1 rw`,
		`short line`,
	)
	got, err := MountsUnder("/tmp/jail/")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"/tmp/jail": true, "/tmp/jail/usr": true, "/tmp/jail/with space": true, `/tmp/jail/bad\9zz`: true}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for _, g := range got {
		if !want[g] {
			t.Errorf("unexpected %q (sibling /tmp/jail2 must not match)", g)
		}
	}
	if !strings.HasPrefix(got[0], "/tmp/jail/") {
		t.Errorf("deepest mounts must come first: %v", got)
	}
}

func TestUnmountAllNothingMounted(t *testing.T) {
	withMountInfo(t, rootMount)
	if err := UnmountAll("/tmp/nothing-here"); err != nil {
		t.Fatal(err)
	}
	if failed := UnmountList(nil); failed != nil {
		t.Fatalf("empty list: %v", failed)
	}
}

func TestUnmountAllReportsStuckMounts(t *testing.T) {
	// The fixture always shows a mount, and unprivileged unmount fails:
	// UnmountAll must give up with an error, not loop or claim success.
	if os.Geteuid() == 0 {
		t.Skip("as root the unmount attempt would be real")
	}
	withMountInfo(t, rootMount, "50 29 0:40 / /tmp/sbx-stuck rw - tmpfs tmpfs rw")
	if err := UnmountAll("/tmp/sbx-stuck"); err == nil || !strings.Contains(err.Error(), "still present") {
		t.Fatalf("want stuck-mount error, got %v", err)
	}
	if failed := UnmountList([]string{"/tmp/sbx-stuck-not-mounted"}); len(failed) != 1 {
		t.Fatalf("unprivileged unmount must be reported failed: %v", failed)
	}
}

func TestIsReadOnlyMount(t *testing.T) {
	if IsReadOnlyMount(filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("missing path is not a read-only mount")
	}
	_ = IsReadOnlyMount("/proc/sys")
}

func TestFaultSeam(t *testing.T) {
	if FaultActive() || Fault("s", "/d", []string{"a"})[0] != "a" {
		t.Fatal("fault must be inactive by default and pass mounts through")
	}
	seams.TeardownFault = func(stage, dir string, mounts []string) []string { return nil }
	t.Cleanup(func() { seams.TeardownFault = nil })
	if !FaultActive() || Fault("s", "/d", []string{"a"}) != nil {
		t.Fatal("installed fault must be used")
	}
}

func TestDeviceOfNonUnix(t *testing.T) {
	if _, ok := deviceOf(fakeInfo{}); ok {
		t.Fatal("info without Stat_t has no device")
	}
}

func TestRemoveDirsMissingIsFine(t *testing.T) {
	if err := removeDirs([]string{filepath.Join(t.TempDir(), "gone")}); err == nil {
		t.Fatal("reading a missing dir must error")
	}
}

// Real mounts: a bind of a directory that stays mounted must block removal
// and the bound source must survive. Container-only.
func TestTeardownWithRealBindMount(t *testing.T) {
	testenv.RequireDisposableRoot(t)
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "precious"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	g, root := mkTree(t)
	dst := filepath.Join(root, "bin")
	if err := syscall.Mount(src, dst, "", syscall.MS_BIND, ""); err != nil {
		t.Skipf("bind mount unavailable: %v", err)
	}
	err := g.RemoveTree(root)
	if err == nil {
		t.Fatal("remove must refuse while bound")
	}
	if err := g.Teardown(root); err != nil {
		t.Fatalf("teardown should unmount then remove: %v", err)
	}
	if _, err := os.Stat(filepath.Join(src, "precious")); err != nil {
		t.Fatalf("bind source was damaged: %v", err)
	}
}

type fakeInfo struct{ os.FileInfo }

func (fakeInfo) Sys() any { return nil }

// otherDevice reports path p as living on another filesystem.
type otherDevice struct{ os.FileInfo }

func (o otherDevice) Sys() any {
	st := *o.FileInfo.Sys().(*syscall.Stat_t)
	st.Dev++
	return &st
}

func withLstat(t *testing.T, f func(string) (os.FileInfo, error)) {
	t.Helper()
	old := lstat
	lstat = f
	t.Cleanup(func() { lstat = old })
}

// A directory on another device that the mount table does not show (e.g. a
// mount in another namespace) must still stop removal before any deletion.
func TestRemoveRefusesCrossDevice(t *testing.T) {
	g, root := mkTree(t)
	withMountInfo(t, rootMount)
	bin := filepath.Join(root, "bin")
	withLstat(t, func(p string) (os.FileInfo, error) {
		fi, err := os.Lstat(p)
		if err == nil && p == bin {
			return otherDevice{fi}, nil
		}
		return fi, err
	})
	if err := g.RemoveTree(root); !errors.Is(err, ErrCrossDevice) {
		t.Fatalf("want ErrCrossDevice, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "usr/lib/libc.so")); err != nil {
		t.Fatalf("nothing may be deleted on refusal: %v", err)
	}
}

func TestRemoveStatFailures(t *testing.T) {
	g, root := mkTree(t)
	withMountInfo(t, rootMount)
	boom := errors.New("stat failed")
	withLstat(t, func(string) (os.FileInfo, error) { return nil, boom })
	if err := g.RemoveTree(root); !errors.Is(err, boom) {
		t.Fatalf("root stat error: %v", err)
	}
	withLstat(t, func(p string) (os.FileInfo, error) {
		fi, err := os.Lstat(p)
		if p == root {
			return fakeInfo{fi}, err
		}
		return fi, err
	})
	if err := g.RemoveTree(root); err == nil || !strings.Contains(err.Error(), "cannot determine device") {
		t.Fatalf("unknown device: %v", err)
	}
	withLstat(t, func(p string) (os.FileInfo, error) {
		if p != root {
			return nil, boom
		}
		return os.Lstat(p)
	})
	if err := g.RemoveTree(root); !errors.Is(err, boom) {
		t.Fatalf("subdir stat error: %v", err)
	}
}

func TestRemoveWalkError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	g, root := mkTree(t)
	withMountInfo(t, rootMount)
	locked := filepath.Join(root, "usr")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	if err := g.RemoveTree(root); err == nil {
		t.Fatal("unreadable subdir must stop removal")
	}
	if _, err := os.Stat(filepath.Join(root, "bin/ls")); err != nil {
		t.Fatalf("walk errors must stop before deleting: %v", err)
	}
}

func TestRemoveDirsFailures(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sub", "f"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(dir, "sub"), 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "sub"), 0o755) })
	if err := removeDirs([]string{filepath.Join(dir, "sub")}); err == nil {
		t.Fatal("undeletable file must be reported")
	}
	if err := os.Chmod(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "sub", "f")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if err := removeDirs([]string{filepath.Join(dir, "sub")}); err == nil {
		t.Fatal("undeletable dir must be reported")
	}
}

// Entries that are not directories in the walk list (here: a nested dir the
// list omitted) make the parent's removal fail instead of being recursed.
func TestRemoveDirsLeavesUnlistedSubdirs(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	if err := os.MkdirAll(filepath.Join(dir, "sub", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeDirs([]string{dir}); err == nil {
		t.Fatal("non-empty unlisted subdir must make removal fail")
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "deep")); err != nil {
		t.Fatalf("unlisted subtree must survive: %v", err)
	}
}

// The refused tree is a canary under t.TempDir(): even if validation
// regressed, only test data could be lost (never pass real host paths to a
// function that deletes).
func TestTeardownValidatesFirst(t *testing.T) {
	base := t.TempDir()
	victim := filepath.Join(base, "not-a-sandbox")
	if err := os.MkdirAll(victim, 0o755); err != nil {
		t.Fatal(err)
	}
	canary := filepath.Join(victim, "canary")
	if err := os.WriteFile(canary, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	withMountInfo(t, rootMount)
	g := Guard{Bases: []string{base}, Prefix: "sbx-"}
	if err := g.Teardown(victim); err == nil || !strings.Contains(err.Error(), "refusing") {
		t.Fatalf("teardown must validate before unmounting: %v", err)
	}
	if _, err := os.Stat(canary); err != nil {
		t.Fatalf("refused tree was touched: %v", err)
	}
}

func TestMountsUnderScanError(t *testing.T) {
	withMountInfo(t, strings.Repeat("x", 2*1024*1024))
	if _, err := MountsUnder("/tmp"); err == nil {
		t.Fatal("over-long mountinfo line must be an error")
	}
}
