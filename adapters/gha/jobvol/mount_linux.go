//go:build linux

package jobvol

import (
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox/adapters/gha/stage"
)

// The syscalls (variables for tests).
var (
	mount        = unix.Mount
	unmount      = unix.Unmount
	openTree     = unix.OpenTree
	mountSetattr = unix.MountSetattr
	moveMount    = unix.MoveMount
	isMountPoint = stage.IsMountPoint
)

// HostMounter implements Mounter with mount(2) and the new mount API.
type HostMounter struct{}

// EnsureShared binds dir onto itself (unless it is a mount point already)
// and marks it shared.
func (HostMounter) EnsureShared(dir string) error {
	if !isMountPoint(dir) {
		if err := mount(dir, dir, "", unix.MS_BIND, ""); err != nil {
			return fmt.Errorf("bind %s: %w", dir, err)
		}
	}
	return mount("", dir, "", unix.MS_SHARED, "")
}

// AttachIDMapped: open_tree(CLONE) + mount_setattr(IDMAP) + move_mount.
func (HostMounter) AttachIDMapped(src, dst string, pid int, readOnly, noExec bool) error {
	userns, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", pid))
	if err != nil {
		return fmt.Errorf("open userns of pid %d: %w", pid, err)
	}
	defer userns.Close()
	tree, err := openTree(unix.AT_FDCWD, src, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return fmt.Errorf("open_tree %s: %w", src, err)
	}
	defer unix.Close(tree)
	set := uint64(unix.MOUNT_ATTR_IDMAP | unix.MOUNT_ATTR_NOSUID | unix.MOUNT_ATTR_NODEV)
	if readOnly {
		set |= unix.MOUNT_ATTR_RDONLY
	}
	if noExec {
		set |= unix.MOUNT_ATTR_NOEXEC
	}
	attr := &unix.MountAttr{Attr_set: set, Userns_fd: uint64(userns.Fd())}
	if err := mountSetattr(tree, "", unix.AT_EMPTY_PATH, attr); err != nil {
		return fmt.Errorf("idmap %s: %w", src, err)
	}
	if err := moveMount(tree, "", unix.AT_FDCWD, dst, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		return fmt.Errorf("move_mount to %s: %w", dst, err)
	}
	return nil
}

// Detach unmounts dst until nothing is mounted on it.
func (HostMounter) Detach(dst string) error {
	for i := 0; i < 8 && isMountPoint(dst); i++ {
		if err := unmount(dst, unix.MNT_DETACH); err != nil && !errors.Is(err, unix.EINVAL) {
			return fmt.Errorf("umount %s: %w", dst, err)
		}
	}
	return nil
}
