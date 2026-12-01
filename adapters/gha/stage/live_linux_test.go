//go:build linux

package stage

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// TestLiveStage stages a directory with real mount(2) and checks the
// flags hold: no writes, no exec, a new bind of the stage keeps them.
// Root only, and only where WISP_DISPOSABLE_TEST_ENV=1 (a throwaway
// container): it mounts.
func TestLiveStage(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("WISP_DISPOSABLE_TEST_ENV") != "1" {
		t.Skip("needs root in a disposable container")
	}
	base := t.TempDir()
	src := filepath.Join(base, "src")
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "run.sh"), []byte("#!/bin/sh\necho ran\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	h := Host{Dir: filepath.Join(base, "stage")}
	f := Flags{ReadOnly: true, NoExec: true, NoSuid: true, NoDev: true}
	dst, err := h.Stage("live-shared", src, f)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Unstage("live-shared") })
	if again, err := h.Stage("live-shared", src, f); err != nil || again != dst {
		t.Fatalf("not reused: %s %v", again, err)
	}
	if got, err := (Checker{Dir: h.Dir}).Stage("live-shared", src, f); err != nil || got != dst {
		t.Fatalf("checker: %s %v", got, err)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(dst, &st); err != nil {
		t.Fatal(err)
	}
	want := int64(unix.ST_RDONLY | unix.ST_NOEXEC | unix.ST_NOSUID | unix.ST_NODEV)
	if st.Flags&want != want {
		t.Fatalf("flags %#x, want %#x set", st.Flags, want)
	}
	if err := os.WriteFile(filepath.Join(dst, "x"), nil, 0o600); err == nil {
		t.Fatal("wrote to a read-only stage")
	}
	if out, err := exec.Command(filepath.Join(dst, "run.sh")).CombinedOutput(); err == nil {
		t.Fatalf("exec on a noexec stage: %s", out)
	}
	// a fresh bind of the stage (what a container's bind mount is) keeps them
	rebind := filepath.Join(base, "rebind")
	if err := os.Mkdir(rebind, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := unix.Mount(dst, rebind, "", unix.MS_BIND, ""); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Unmount(rebind, unix.MNT_DETACH) }()
	if err := unix.Statfs(rebind, &st); err != nil || st.Flags&want != want {
		t.Fatalf("rebind flags %#x %v", st.Flags, err)
	}
	// a replaced source is re-staged
	if err := os.Rename(src, src+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(src, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := (Checker{Dir: h.Dir}).Stage("live-shared", src, f); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale not seen: %v", err)
	}
	if _, err := h.Stage("live-shared", src, f); err != nil || !sameFile(dst, src) {
		t.Fatalf("restage: %v", err)
	}
}
