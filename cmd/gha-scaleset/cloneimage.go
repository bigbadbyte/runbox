package main

// Daemon-managed image for a cloned volume (rfc GHA-032, QUESTIONS Q9):
// with volumes.docker.source.clone.image.size, the root phase creates a
// sparse image file, formats it with the backend's file system (btrfs) and
// loop-mounts it at uri (direct I/O, discard=async), for hosts without a
// spare disk. Growing image.size grows it online; shrinking is refused
// (internal/diskimg).

import (
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/clonevol"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/diskimg"
)

// cloneImages: the managed images of all profiles (each uri once).
func cloneImages(res *config.Resolved) ([]diskimg.Image, error) {
	var out []diskimg.Image
	seen := map[string]bool{}
	for _, p := range res.Profiles {
		cs := p.Config.Volumes.Clone()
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
			return nil, fmt.Errorf("volumes.docker.source.clone.image: backend %q has no managed image", cs.Backend)
		}
		out = append(out, diskimg.Image{File: cs.ImageFile(), Mount: cs.URI, SizeMB: (size + 1<<20 - 1) >> 20,
			Preallocate: cs.Image.Preallocate, NoExec: true, FS: info.ImageFS})
	}
	return out, nil
}

// ensureImage and directIO are diskimg's (variables for tests).
var (
	ensureImage = func(im diskimg.Image) (string, error) { return diskimg.Ensure(diskimg.System, im) }
	directIO    = diskimg.DirectIO
)

// setupCloneImages (root phase): create/grow and mount every managed
// image. A uri that already holds data on the host file system (not a
// mount yet) is refused rather than hidden under the new mount.
func setupCloneImages(res *config.Resolved, log *slog.Logger) error {
	ims, err := cloneImages(res)
	if err != nil {
		return err
	}
	for _, im := range ims {
		if !isMountpoint(im.Mount) {
			if ents, _ := os.ReadDir(im.Mount); len(ents) > 0 {
				return fmt.Errorf("volumes.docker.source.clone.uri %s is not empty and not a mount: refusing to mount the image over it (move its contents away or use another uri)", im.Mount)
			}
		}
		action, err := ensureImage(im)
		if err != nil {
			return fmt.Errorf("volumes.docker.source.clone.image %s: %w", im.File, err)
		}
		if !isMountpoint(im.Mount) {
			return errors.New(im.File + " is not mounted at " + im.Mount + " after setup (gha-scaleset.service must not use mount-namespace sandboxing)")
		}
		dio, derr := directIO(im.Mount)
		log.Info("cloned volume: "+im.FS+" image "+action, "image", im.File, "uri", im.Mount, "sizeMB", im.SizeMB, "directIO", dio)
		if !dio {
			log.Warn("cloned volume image without direct I/O (writes are cached twice, slower); the kernel refused it for this backing file system", "uri", im.Mount, "err", derr)
		}
	}
	return nil
}
