// Package safefs tears down sandbox directories that host bind mounts are
// layered onto, without ever deleting through a mount.
//
// INCIDENT 2026-10-29 (wisp): a jail bind-mounted host /usr/bin read-WRITE
// (the read-only remount failed and was logged as non-fatal), cleanup's
// unmount silently failed, and os.RemoveAll(jail) recursed through the
// still-live bind mount and deleted the host's /usr/bin. These helpers make
// that impossible:
//
//   - removal never proceeds while ANY mount remains at or below the root
//     (checked against the kernel's mount table, not assumed from bookkeeping);
//   - the walk never descends into a directory on a different device than
//     the root (a bind mount the mount table failed to show is still caught);
//   - removal is limited to directories this module created (Guard);
//   - unmount failures are errors; the directory is then left in place (a
//     leaked temp dir is harmless, a deleted host tree is not).
package safefs

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
)

// MountsUnder returns the mount points at or below root, deepest first.
func MountsUnder(root string) ([]string, error) {
	root = filepath.Clean(root)
	f, err := os.Open(seams.MountInfo())
	if err != nil {
		return nil, fmt.Errorf("read mount table: %w", err)
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 5 {
			continue
		}
		mp := unescapeMountPath(fields[4])
		if mp == root || strings.HasPrefix(mp, root+"/") {
			out = append(out, mp)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read mount table: %w", err)
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out, nil
}

// unescapeMountPath decodes the octal escapes (\040 etc.) used in mountinfo.
func unescapeMountPath(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			var v int
			if _, err := fmt.Sscanf(s[i+1:i+4], "%3o", &v); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// UnmountAll unmounts every mount at or below root, deepest first, retrying
// with a lazy detach, and verifies against the mount table that none remain.
func UnmountAll(root string) error {
	for pass := 0; ; pass++ {
		mps, err := MountsUnder(root)
		if err != nil {
			return err
		}
		if len(mps) == 0 {
			return nil
		}
		if pass == 3 {
			return fmt.Errorf("mounts still present under %s: %v", root, mps)
		}
		for _, mp := range mps {
			if err := syscall.Unmount(mp, 0); err != nil {
				_ = syscall.Unmount(mp, syscall.MNT_DETACH)
			}
		}
	}
}

// UnmountList unmounts the given mounts in reverse order, falling back to a
// lazy detach, and returns the ones that could not be unmounted. Removal must
// not rely on it: Guard.Teardown re-checks the real mount table.
func UnmountList(mounts []string) []string {
	var failed []string
	for i := len(mounts) - 1; i >= 0; i-- {
		if err := syscall.Unmount(mounts[i], 0); err != nil {
			if derr := syscall.Unmount(mounts[i], syscall.MNT_DETACH); derr != nil {
				failed = append(failed, mounts[i])
			}
		}
	}
	return failed
}

// IsReadOnlyMount reports whether path is on a read-only mount, per statfs.
func IsReadOnlyMount(path string) bool {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return false
	}
	return st.Flags&0x1 != 0 // ST_RDONLY
}
