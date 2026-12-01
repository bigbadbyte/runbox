package sandboxtest

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Image is a local image of the fake Engine.
type Image struct {
	ID     string
	Labels map[string]string
	From   string // the container image a committed image was made from
	// For ImageConfig and ExportImage (engine.ImageExporter).
	Env, Entrypoint, Cmd []string
	Tar                  []byte // the flattened root filesystem
}

// PutImage adds a local image (ImageInfo answers for it).
func (e *Engine) PutImage(ref string, img Image) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.images == nil {
		e.images = map[string]Image{}
	}
	img.Labels = maps.Clone(img.Labels)
	img.Tar = slices.Clone(img.Tar)
	e.images[ref] = img
}

// Images returns the local images by ref.
func (e *Engine) Images() map[string]Image {
	e.mu.Lock()
	defer e.mu.Unlock()
	return maps.Clone(e.images)
}

// Volumes returns the named volumes, sorted.
func (e *Engine) Volumes() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Sorted(maps.Keys(e.volumes))
}

// ImageInfo implements engine.Keeper: an image put or committed; any other
// ref is ErrNotFound ("imageinfo" in Errs fails it).
func (e *Engine) ImageInfo(_ context.Context, ref string) (string, map[string]string, error) {
	if err := e.err("imageinfo"); err != nil {
		return "", nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	img, ok := e.images[ref]
	if !ok {
		return "", nil, fmt.Errorf("%w: image %s", engine.ErrNotFound, ref)
	}
	return img.ID, maps.Clone(img.Labels), nil
}

// Commit implements engine.Keeper: image ref with labels, made from the
// container ("commit" in Errs fails it).
func (e *Engine) Commit(_ context.Context, id, ref string, labels map[string]string) error {
	if err := e.err("commit"); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	c, err := e.find(id)
	if err != nil {
		return err
	}
	if e.images == nil {
		e.images = map[string]Image{}
	}
	e.seq++
	e.images[ref] = Image{ID: fmt.Sprintf("sha256:commit%d", e.seq), Labels: maps.Clone(labels), From: c.image}
	return nil
}

// RemoveImage implements engine.Keeper ("rmi" in Errs fails it).
func (e *Engine) RemoveImage(_ context.Context, ref string) error {
	if err := e.err("rmi"); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.images[ref]; !ok {
		return fmt.Errorf("%w: image %s", engine.ErrNotFound, ref)
	}
	delete(e.images, ref)
	return nil
}

// RemoveVolume implements engine.Keeper ("rmvolume" in Errs fails it).
func (e *Engine) RemoveVolume(_ context.Context, name string) error {
	if err := e.err("rmvolume"); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.volumes[name] {
		return fmt.Errorf("%w: volume %s", engine.ErrNotFound, name)
	}
	delete(e.volumes, name)
	return nil
}
