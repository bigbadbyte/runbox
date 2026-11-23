package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
)

// ErrCrossDevice reports that removal hit another filesystem.
var ErrCrossDevice = errors.New("refusing to remove across a filesystem boundary")

// lstat is os.Lstat; a variable so tests can simulate other devices.
var lstat = os.Lstat

// Guard limits removal to directories a sandbox driver created: an absolute,
// clean path whose first component below one of Bases starts with Prefix.
type Guard struct {
	Bases  []string // allowed parent directories (e.g. os.TempDir())
	Prefix string   // required name prefix of the first component below a base
}

// Validate is a pure check (no filesystem access) that path is a tree this
// guard may remove. Anything else — "/", "/root", relative paths, traversal,
// an empty prefix — is refused before any filesystem call is made. Tests
// exercise dangerous inputs ONLY against this function, never against code
// that deletes.
func (g Guard) Validate(path string) error {
	if path == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("refusing to remove %q: not an absolute path", path)
	}
	clean := filepath.Clean(path)
	if clean != path && clean+"/" != path {
		return fmt.Errorf("refusing to remove %q: path is not clean", path)
	}
	if strings.TrimSpace(g.Prefix) == "" {
		return fmt.Errorf("refusing to remove %q: guard has no name prefix", path)
	}
	for _, base := range g.Bases {
		b := filepath.Clean(base)
		if b == "/" || !filepath.IsAbs(b) || !strings.HasPrefix(clean, b+"/") {
			continue
		}
		rel := strings.TrimPrefix(clean, b+"/")
		if first := strings.SplitN(rel, "/", 2)[0]; strings.HasPrefix(first, g.Prefix) {
			return nil
		}
		return fmt.Errorf("refusing to remove %q: not a %s* sandbox directory", path, g.Prefix)
	}
	return fmt.Errorf("refusing to remove %q: outside the sandbox base directories", path)
}

// RemoveTree removes root and its contents, but refuses (before deleting
// anything) if the tree contains a mount point or any directory on a
// different device than root — it can never delete through a bind mount.
// Symlinks are removed, never followed. A missing root is not an error.
func (g Guard) RemoveTree(root string) error {
	if err := g.Validate(root); err != nil {
		return err
	}
	root = filepath.Clean(root)
	if mps, err := MountsUnder(root); err != nil {
		return err
	} else if len(mps) > 0 {
		return fmt.Errorf("refusing to remove %s: still mounted: %v", root, mps)
	}
	dirs, err := sameDeviceDirs(root)
	if err != nil || dirs == nil {
		return err
	}
	return removeDirs(dirs)
}

// sameDeviceDirs walks root and returns its directories in walk order, or an
// error if any directory is on another device. nil, nil = root is missing.
func sameDeviceDirs(root string) ([]string, error) {
	rootInfo, err := lstat(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	rootDev, ok := deviceOf(rootInfo)
	if !ok {
		return nil, fmt.Errorf("refusing to remove %s: cannot determine device", root)
	}
	var dirs []string
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		if !d.IsDir() {
			return nil
		}
		info, err := lstat(p)
		if err != nil {
			return err
		}
		if dev, ok := deviceOf(info); !ok || dev != rootDev {
			return fmt.Errorf("%w: %s", ErrCrossDevice, p)
		}
		dirs = append(dirs, p)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return dirs, nil
}

// removeDirs deletes the entries of each directory, then the directory,
// deepest first. Deeper directories are already gone when their parent is
// emptied; anything that appeared meanwhile makes the removal fail.
func removeDirs(dirs []string) error {
	for i := len(dirs) - 1; i >= 0; i-- {
		entries, err := os.ReadDir(dirs[i])
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := os.Remove(filepath.Join(dirs[i], e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		if err := os.Remove(dirs[i]); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return nil
}

func deviceOf(info os.FileInfo) (uint64, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Dev), true
}

// Teardown unmounts everything under dir and then removes it safely. dir is
// validated before anything is unmounted. If unmounting cannot be verified
// the directory is LEFT IN PLACE.
func (g Guard) Teardown(dir string) error {
	if err := g.Validate(dir); err != nil {
		return err
	}
	if err := UnmountAll(dir); err != nil {
		return fmt.Errorf("teardown %s: %w (directory left in place)", dir, err)
	}
	if err := g.RemoveTree(dir); err != nil {
		return fmt.Errorf("teardown %s: %w (directory left in place)", dir, err)
	}
	return nil
}

// Fault calls the test-only teardown fault seam if set; otherwise it
// returns mounts unchanged. Drivers call it right before unmounting.
func Fault(stage, dir string, mounts []string) []string {
	f := seams.Fault()
	if f == nil {
		return mounts
	}
	return f(stage, dir, mounts)
}

// FaultActive reports whether a test fault is installed.
func FaultActive() bool { return seams.Fault() != nil }
