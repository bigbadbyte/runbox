//go:build linux

package stage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// mount and unmount are the syscalls (variables for tests).
var (
	mount   = unix.Mount
	unmount = unix.Unmount
)

// Host stages volumes on the host (root: mount(2)).
type Host struct{ Dir string }

// Unstage removes every staging mount of key (any flags): unmounted
// (lazily) and its target removed. Absent is no error.
func (h Host) Unstage(key string) error {
	ms, _ := filepath.Glob(filepath.Join(h.Dir, key+"-*"))
	var errs []error
	for _, m := range ms {
		if IsMountPoint(m) {
			if err := unmount(m, unix.MNT_DETACH); err != nil {
				errs = append(errs, fmt.Errorf("unmount %s: %w", m, err))
				continue
			}
		}
		if err := os.Remove(m); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Stage implements Stager.
func (h Host) Stage(key, src string, f Flags) (string, error) {
	st, err := os.Stat(src)
	if err != nil {
		return "", fmt.Errorf("volume source %s: %w", src, err)
	}
	dst := Path(h.Dir, key, src, f)
	if err := os.MkdirAll(h.Dir, 0o700); err != nil {
		return "", err
	}
	if IsMountPoint(dst) {
		if sameFile(dst, src) {
			return dst, nil
		}
		// The source was deleted/recreated (or replaced) after staging: the
		// old bind still points at the deleted directory and every runner
		// start would fail. Re-stage it.
		if err := unmount(dst, unix.MNT_DETACH); err != nil {
			return "", fmt.Errorf("stale staging mount %s: %w", dst, err)
		}
	}
	if err := makeMountTarget(dst, st.IsDir()); err != nil {
		return "", err
	}
	if err := mount(src, dst, "", unix.MS_BIND, ""); err != nil {
		return "", fmt.Errorf("bind %s: %w", src, err)
	}
	if err := mount("", dst, "", remountFlags(f), ""); err != nil {
		_ = unmount(dst, unix.MNT_DETACH)
		return "", fmt.Errorf("apply flags to %s: %w", dst, err)
	}
	// private: mounts inside the source must not propagate through the stage.
	_ = mount("", dst, "", unix.MS_PRIVATE, "")
	return dst, nil
}

// Checker is the unprivileged side: the staging mount the root phase made
// for src and f must be there and, where both can be read, still bind src
// (a source deleted and recreated since is stale; a restart re-stages it).
type Checker struct{ Dir string }

// Stage implements Stager without mounting.
func (c Checker) Stage(key, src string, f Flags) (string, error) {
	dst := Path(c.Dir, key, src, f)
	if !IsMountPoint(dst) {
		return "", fmt.Errorf("no staging mount of %s at %s (the root phase, -setup-network, makes it)", src, dst)
	}
	_, e1 := os.Stat(src)
	_, e2 := os.Stat(dst)
	if e1 == nil && e2 == nil && !sameFile(dst, src) {
		return "", fmt.Errorf("staging mount %s is stale (%s was replaced); restart to re-stage it", dst, src)
	}
	return dst, nil
}

// makeMountTarget creates the bind target: a directory for a directory
// source (existing is fine), else an empty file (file/socket/device).
func makeMountTarget(dst string, dir bool) error {
	if dir {
		if err := os.Mkdir(dst, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		return nil
	}
	fh, err := os.OpenFile(dst, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		return err
	}
	return fh.Close()
}

// remountFlags returns the bind-remount flags applying f.
func remountFlags(f Flags) uintptr {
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
	return flags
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

// MountInfo is the mount table IsMountPoint reads (a variable for tests).
var MountInfo = "/proc/self/mountinfo"

// IsMountPoint reports whether p is a mount point.
func IsMountPoint(p string) bool {
	b, err := os.ReadFile(MountInfo)
	if err != nil {
		return false
	}
	clean := filepath.Clean(p)
	for line := range strings.SplitSeq(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) > 4 && unescapeMount(f[4]) == clean {
			return true
		}
	}
	return false
}

func unescapeMount(s string) string {
	r := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return r.Replace(s)
}
