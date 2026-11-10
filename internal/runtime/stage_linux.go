//go:build linux

package runtime

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// Stage implements Stager.
func (h HostStager) Stage(key, src string, f Flags) (string, error) {
	st, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("volume source %s: %w", src, err)
	}
	// Name encodes src and flags so a config change produces a new staging mount.
	sum := sha256.Sum256([]byte(fmt.Sprintf("%s|%v", filepath.Clean(src), f)))
	dst := filepath.Join(h.Dir, key+"-"+hex.EncodeToString(sum[:6]))
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		return "", err
	}
	if isMountPoint(dst) {
		if sameFile(dst, src) {
			return dst, nil
		}
		// The source was deleted/recreated (or replaced) after staging: the
		// old bind still points at the deleted directory ("//deleted" in
		// mountinfo) and every runner start would fail. Re-stage it.
		if err := unix.Unmount(dst, unix.MNT_DETACH); err != nil {
			return "", fmt.Errorf("stale staging mount %s: %w", dst, err)
		}
	}
	if st.IsDir() {
		if err := os.Mkdir(dst, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", err
		}
	} else {
		fh, err := os.OpenFile(dst, os.O_CREATE|os.O_RDONLY, 0o600) // mount target for a file/socket/device
		if err != nil {
			return "", err
		}
		fh.Close()
	}
	if err := unix.Mount(src, dst, "", unix.MS_BIND, ""); err != nil {
		return "", fmt.Errorf("bind %s: %w", src, err)
	}
	flags := uintptr(unix.MS_BIND | unix.MS_REMOUNT)
	if f.ReadOnly {
		flags |= unix.MS_RDONLY
	}
	if f.NoExec {
		flags |= unix.MS_NOEXEC
	}
	if f.NoSuid {
		flags |= unix.MS_NOSUID
	}
	if f.NoDev {
		flags |= unix.MS_NODEV
	}
	if err := unix.Mount("", dst, "", flags, ""); err != nil {
		_ = unix.Unmount(dst, unix.MNT_DETACH)
		return "", fmt.Errorf("apply flags to %s: %w", dst, err)
	}
	// private: mounts inside the source must not propagate through the stage.
	_ = unix.Mount("", dst, "", unix.MS_PRIVATE, "")
	return dst, nil
}

// sameFile reports whether a and b are the same inode (a staging mount and
// its current source).
func sameFile(a, b string) bool {
	var sa, sb unix.Stat_t
	if unix.Stat(a, &sa) != nil || unix.Stat(b, &sb) != nil {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}
