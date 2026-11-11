// Package diskimg provides true hard disk caps (rfc GHA-009): an ext4 file
// system in an image file of exactly the cap, loop-mounted where the data
// lives. Used for each runner's own disk (runner.resources.max.diskMB); the same helper
// backs registryCache.storage.image and volume images.
//
// Images are sparse unless Preallocate (then fallocate reserves the space
// now). Mounted nodev,nosuid (+noexec when asked). Growing is online
// (resize2fs), shrinking is refused.
package diskimg

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// Image describes one image file and its mount point.
type Image struct {
	File        string // image file
	Mount       string // mount point
	SizeMB      int64
	Preallocate bool
	NoExec      bool
}

// Exec runs a command (faked in tests).
type Exec func(name string, args ...string) (string, error)

// Mount operations (syscalls on Linux; replaced in tests).
var (
	mountLoop       = sysMountLoop
	unmount         = sysUnmount
	loopDevOf       = sysLoopDevOf
	refreshCapacity = sysRefreshCapacity
)

// System runs real commands.
func System(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Ensure creates (if missing), grows (if smaller) and mounts the image.
// Idempotent: an already mounted image of the right size is left alone.
func Ensure(x Exec, im Image) (string, error) {
	if im.SizeMB < 1 {
		return "", errors.New("diskimg: size must be >= 1 MB")
	}
	if err := os.MkdirAll(filepath.Dir(im.File), 0o700); err != nil {
		return "", err
	}
	if err := os.MkdirAll(im.Mount, 0o755); err != nil {
		return "", err
	}
	action, err := sizeImage(x, im)
	if err != nil {
		return "", err
	}
	if !mounted(im.Mount) {
		if err := mountLoop(im.File, im.Mount, im.NoExec); err != nil {
			return "", err
		}
	}
	if action == "grown" {
		if err := growFS(x, im.Mount); err != nil {
			return "", err
		}
	}
	return action, nil
}

// sizeImage makes the image file exactly im.SizeMB: creates and formats it
// if missing ("created"), extends it if smaller ("grown"), else "kept".
// Shrinking is refused.
func sizeImage(x Exec, im Image) (string, error) {
	want := im.SizeMB << 20
	st, err := os.Stat(im.File)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := createImage(x, im, want); err != nil {
			return "", err
		}
		return "created", nil
	case err != nil:
		return "", err
	case st.Size() > want:
		return "", fmt.Errorf("diskimg %s: is %d MB, configured %d MB: shrinking is not supported (remove the image to recreate it)", im.File, st.Size()>>20, im.SizeMB)
	case st.Size() < want:
		if err := os.Truncate(im.File, want); err != nil {
			return "", err
		}
		return "grown", nil
	}
	return "kept", nil
}

// createImage creates a new sparse image file of want bytes (fallocated
// with Preallocate) and formats it ext4. A failed fallocate/mkfs removes it.
func createImage(x Exec, im Image, want int64) error {
	f, err := os.OpenFile(im.File, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	err = f.Truncate(want)
	f.Close()
	if err != nil {
		return err
	}
	if im.Preallocate {
		if _, err := x("fallocate", "-l", strconv.FormatInt(want, 10), im.File); err != nil {
			_ = os.Remove(im.File)
			return err
		}
	}
	if _, err := x("mkfs.ext4", "-q", "-F", "-m", "0", "-E", "lazy_itable_init=1,lazy_journal_init=1", im.File); err != nil {
		_ = os.Remove(im.File)
		return err
	}
	return nil
}

// growFS makes the loop device behind mount see the grown file and resizes
// the file system online.
func growFS(x Exec, mount string) error {
	dev, err := loopDevOf(filepath.Clean(mount))
	if err != nil {
		return err
	}
	if err := refreshCapacity(dev); err != nil {
		return err
	}
	_, err = x("resize2fs", dev)
	return err
}

// Remove unmounts and deletes the image (runner removal). Missing = ok.
func Remove(x Exec, im Image) error {
	if mounted(im.Mount) {
		if err := unmount(im.Mount); err != nil {
			return err
		}
	}
	_ = os.Remove(im.Mount)
	if err := os.Remove(im.File); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// mountsFile is /proc/self/mountinfo (overridable in tests).
var mountsFile = "/proc/self/mountinfo"

func mounted(dir string) bool {
	b, err := os.ReadFile(mountsFile)
	if err != nil {
		return false
	}
	clean := filepath.Clean(dir)
	for _, l := range strings.Split(string(b), "\n") {
		f := strings.Fields(l)
		if len(f) > 4 && f[4] == clean {
			return true
		}
	}
	return false
}
