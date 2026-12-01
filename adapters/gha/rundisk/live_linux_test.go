//go:build linux

package rundisk

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// TestLiveDisk makes a real runner disk: an ext4 image of the cap,
// loop-mounted, with its docker and work directories; the cap holds (a
// write past it fails with ENOSPC); release unmounts and deletes it. Root
// only, and only where WISP_DISPOSABLE_TEST_ENV=1 (a throwaway container):
// it attaches loop devices and mounts.
func TestLiveDisk(t *testing.T) {
	if os.Getuid() != 0 || os.Getenv("WISP_DISPOSABLE_TEST_ENV") != "1" {
		t.Skip("needs root in a disposable container")
	}
	d := Images{Root: filepath.Join(t.TempDir(), Dir), SizeMB: 64}
	t.Cleanup(func() { _ = d.Release(runner) })
	if err := d.Prepare(runner); err != nil {
		t.Fatal(err)
	}
	if err := d.Prepare(runner); err != nil {
		t.Fatal("prepare is not idempotent:", err)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(filepath.Join(d.Root, runner), &st); err != nil {
		t.Fatal(err)
	}
	if size := int64(st.Blocks) * st.Bsize >> 20; st.Type != unix.EXT4_SUPER_MAGIC || size > 64 || size < 48 {
		t.Fatalf("mount: fs %#x, %d MB", st.Type, size)
	}
	wd := WorkDir(d.Root, runner)
	fi, err := os.Stat(wd)
	if err != nil {
		t.Fatal(err)
	}
	if s := fi.Sys().(*syscall.Stat_t); s.Uid != RunnerUID || s.Gid != RunnerGID {
		t.Fatalf("work dir owner %d:%d", s.Uid, s.Gid)
	}
	if names, err := d.Disks(); err != nil || len(names) != 1 || names[0] != runner {
		t.Fatalf("disks %q %v", names, err)
	}
	if err := fill(filepath.Join(DockerDir(d.Root, runner), "big"), 80); err == nil {
		t.Fatal("wrote 80 MB into a 64 MB disk")
	}
	if err := d.Release(runner); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d.Root, runner+imgExt)); !os.IsNotExist(err) {
		t.Fatalf("image left: %v", err)
	}
	if names, _ := d.Disks(); len(names) != 0 {
		t.Fatalf("disks after release %q", names)
	}
}

// fill writes mb MiB to file, syncing; the first error is returned.
func fill(file string, mb int) error {
	f, err := os.Create(file)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 1<<20)
	for range mb {
		if _, err := f.Write(buf); err != nil {
			return err
		}
	}
	return f.Sync()
}
