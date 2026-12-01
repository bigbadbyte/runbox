package clonemgr

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/clonevol"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/diskimg"
)

// Rollback is -volume-rollback <volume>: the previous base of that
// volume's pool becomes active again (every volume using the same uri
// sees it). Root: it deletes and renames subvolumes.
func Rollback(c *config.Config, volume string, o Options, out io.Writer) error {
	x, ok := c.Volumes[volume]
	if !ok || x.Source.Clone == nil {
		return fmt.Errorf("volumes.%s is not a cloned volume", volume)
	}
	be, err := o.backend(x.Source.Clone.Backend)
	if err != nil {
		return err
	}
	p, err := openPool(be, x, nil)
	if err == nil {
		err = p.Rollback()
	}
	if err != nil {
		return fmt.Errorf("volumes.%s: %w", volume, err)
	}
	uri := x.Source.Clone.URI
	fmt.Fprintf(out, "volumes.%s: previous base of %s is active again (every volume using %s sees it)\n", volume, uri, uri)
	return nil
}

// Check is the preflight (root phase): each cloned volume's uri is a
// directory on a file system its backend handles (btrfs: quotas enabled
// there if not yet); low space is reported.
func Check(c *config.Config, o Options) error {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	for _, x := range c.Volumes.Clones() {
		if err := checkPool(x, o); err != nil {
			return err
		}
	}
	return nil
}

func checkPool(x config.NamedVolume, o Options) error {
	cs := x.Source.Clone
	key := "volumes." + x.Name + ".source.clone"
	be, err := o.backend(cs.Backend)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	hint := " (or set source.clone.image.size: the adapter then creates and mounts a btrfs image there when it starts as root)"
	if cs.Managed() {
		hint = " (source.clone.image is set: the root phase mounts the image; start the adapter as root, with user: to drop privileges)"
	}
	if st, err := os.Stat(cs.URI); err != nil || !st.IsDir() {
		return fmt.Errorf("%s.uri %s must be an existing directory on %s%s", key, cs.URI, cs.Backend, hint)
	}
	if err := be.Check(cs.URI); err != nil {
		return fmt.Errorf("%s.uri: %w%s", key, err, hint)
	}
	if sp, err := spaceOf(be, cs); err == nil {
		(&spaceAlarm{log: o.Log.With("volume", x.Name, "uri", cs.URI)}).observe(sp.Check())
	}
	return nil
}

// plainRepoRE: a rule's repo pattern that is a literal owner/repo.
var plainRepoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// CheckRefRules (preflight): refresh rules on refs need a driver that can
// look runs up, and its credentials need read access to runs and branches.
// Checked for every literal repo a ref rule names; rules with a repo regex
// are only reported (no repository to probe).
func CheckRefRules(ctx context.Context, c *config.Config, pool any, log *slog.Logger) error {
	rf, can := pool.(ci.RefFacts)
	for _, x := range c.Volumes.Clones() {
		for i, r := range x.Source.Clone.Refresh.When {
			if !r.NeedsRef() {
				continue
			}
			key := fmt.Sprintf("volumes.%s.source.clone.refresh.when[%d]", x.Name, i)
			if !can {
				return fmt.Errorf("%s: the CI driver can't report run refs (refs, protectedRef, fork)", key)
			}
			lit := strings.ReplaceAll(r.Repo, `\.`, ".")
			if !plainRepoRE.MatchString(lit) {
				log.Warn(key+": refs/protectedRef with a repo pattern: read access to runs and branches is only checked for literal owner/repo",
					"repo", r.Repo)
				continue
			}
			owner, repo, _ := strings.Cut(lit, "/")
			if err := rf.CheckRefAccess(ctx, owner, repo); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	return nil
}

// Images are the managed images (source.clone.image), each uri once.
func Images(c *config.Config) ([]diskimg.Image, error) {
	var out []diskimg.Image
	seen := map[string]bool{}
	for _, x := range c.Volumes.Clones() {
		cs := x.Source.Clone
		if !cs.Managed() || seen[cs.URI] {
			continue
		}
		seen[cs.URI] = true
		size, err := config.ParseSize(cs.Image.Size)
		if err != nil {
			return nil, err
		}
		info, ok := clonevol.Lookup(cs.Backend)
		if !ok || info.ImageFS == "" { // config validation refuses this first
			return nil, fmt.Errorf("volumes.%s.source.clone.image: backend %q has no managed image", x.Name, cs.Backend)
		}
		out = append(out, diskimg.Image{File: cs.ImageFile(), Mount: cs.URI, SizeMB: (size + 1<<20 - 1) >> 20,
			Preallocate: cs.Image.Preallocate, NoExec: true, FS: info.ImageFS})
	}
	return out, nil
}

// ImageOps are the image steps (diskimg's; fakes in tests).
type ImageOps struct {
	Ensure   func(diskimg.Image) (string, error)
	DirectIO func(mount string) (bool, error)
	Mounted  func(dir string) bool
}

// SetupImages (root phase): create or grow and mount every managed image.
// A uri that already holds data on the host file system (not a mount yet)
// is refused rather than hidden under the new mount.
func SetupImages(c *config.Config, ops ImageOps, log *slog.Logger) error {
	ims, err := Images(c)
	if err != nil {
		return err
	}
	for _, im := range ims {
		if !ops.Mounted(im.Mount) {
			if ents, _ := os.ReadDir(im.Mount); len(ents) > 0 {
				return fmt.Errorf("cloned volume uri %s is not empty and not a mount: refusing to mount the image over it (move its contents away or use another uri)", im.Mount)
			}
		}
		action, err := ops.Ensure(im)
		if err != nil {
			return fmt.Errorf("cloned volume image %s: %w", im.File, err)
		}
		if !ops.Mounted(im.Mount) {
			return errors.New(im.File + " is not mounted at " + im.Mount + " after setup (the service must not use mount-namespace sandboxing)")
		}
		dio, derr := ops.DirectIO(im.Mount)
		log.Info("cloned volume: "+im.FS+" image "+action, "image", im.File, "uri", im.Mount, "sizeMB", im.SizeMB, "directIO", dio)
		if !dio {
			log.Warn("cloned volume image without direct I/O (writes are cached twice, slower); the kernel refused it for this backing file system",
				"uri", im.Mount, "err", derr)
		}
	}
	return nil
}
