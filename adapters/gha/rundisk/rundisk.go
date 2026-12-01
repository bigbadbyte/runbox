// Package rundisk gives each runner its own capped disk (gha-scaleset
// runner.resources.max.diskMB, rfc GHA-009; cmd/gha-scaleset runnerDisk):
// an ext4 image of exactly the cap (diskimg), loop-mounted, whose docker
// and work directories become the runner's /var/lib/docker and
// /home/runner/_work. Loop mounts need root: Images runs as root, the
// unprivileged process goes through the root helper (privhelper).
package rundisk

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
)

// Manager does the root operations: Images directly (as root),
// privhelper.DiskClient through the root helper.
type Manager interface {
	Prepare(runner string) error
	Release(runner string) error
	// Disks names the runners that have an image (stale cleanup).
	Disks() ([]string, error)
}

// Dir is where the images live below the state directory.
const Dir = "disks"

// The runner user (uid/gid 1001 in the image) owns its work directory;
// Sysbox's ID-mapped mounts show host 1001 as 1001 inside.
const (
	RunnerUID = 1001
	RunnerGID = 1001
)

// imgExt is the image files' extension.
const imgExt = ".img"

// Images are the runners' disk images below Root, SizeMB each.
type Images struct {
	Root   string
	SizeMB int64
	X      diskimg.Exec // nil = diskimg.System
}

var _ Manager = Images{}

// FromConfig is the images for c below stateDir; zero when no disk cap
// is set.
func FromConfig(c *config.Config, stateDir string) Images {
	if c.Run.Resources.Max.DiskMB <= 0 {
		return Images{}
	}
	return Images{Root: filepath.Join(stateDir, Dir), SizeMB: c.Run.Resources.Max.DiskMB}
}

// On reports whether a disk cap is configured.
func (d Images) On() bool { return d.SizeMB > 0 }

func (d Images) exec() diskimg.Exec {
	if d.X != nil {
		return d.X
	}
	return diskimg.System
}

func (d Images) img(runner string) diskimg.Image {
	return diskimg.Image{File: filepath.Join(d.Root, runner+imgExt), Mount: filepath.Join(d.Root, runner), SizeMB: d.SizeMB}
}

// The root operations (tests: fakes instead of needing root).
var (
	chown  = os.Chown
	ensure = diskimg.Ensure
	remove = diskimg.Remove
)

// Prepare creates and mounts the runner's image with its docker (0710)
// and work (0755, the runner user's) directories. Idempotent.
func (d Images) Prepare(runner string) error {
	im := d.img(runner)
	if _, err := ensure(d.exec(), im); err != nil {
		return err
	}
	dd, wd := DockerDir(d.Root, runner), WorkDir(d.Root, runner)
	if err := os.MkdirAll(dd, 0o710); err != nil {
		return err
	}
	if err := os.MkdirAll(wd, 0o755); err != nil {
		return err
	}
	return chown(wd, RunnerUID, RunnerGID)
}

// Release unmounts and deletes the runner's image. Missing = ok.
func (d Images) Release(runner string) error { return remove(d.exec(), d.img(runner)) }

// Disks implements Manager: the runners with an image file.
func (d Images) Disks() ([]string, error) {
	ents, err := os.ReadDir(d.Root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if n, ok := strings.CutSuffix(e.Name(), imgExt); ok && !e.IsDir() {
			out = append(out, n)
		}
	}
	return out, nil
}

// DockerDir and WorkDir are the runner's directories on its disk.
func DockerDir(root, runner string) string { return filepath.Join(root, runner, "docker") }

// WorkDir: see DockerDir.
func WorkDir(root, runner string) string { return filepath.Join(root, runner, "work") }

// Mounts are the runner's binds of its disk (config.DiskCapMounts:
// /var/lib/docker, /home/runner/_work); none when root is "".
func Mounts(root, runner string) []sandbox.Mount {
	if root == "" {
		return nil
	}
	return []sandbox.Mount{
		{Source: DockerDir(root, runner), Target: config.DiskCapMounts[0]},
		{Source: WorkDir(root, runner), Target: config.DiskCapMounts[1]},
	}
}
