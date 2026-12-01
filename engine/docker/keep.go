package docker

import (
	"context"
	"fmt"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/mount"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

var _ engine.Keeper = (*Docker)(nil)

// ImageInfo implements engine.Keeper.
func (d *Docker) ImageInfo(ctx context.Context, ref string) (string, map[string]string, error) {
	insp, err := d.c.ImageInspect(ctx, ref)
	if err != nil {
		return "", nil, fmt.Errorf("inspect %s: %w", ref, notFound(err))
	}
	var labels map[string]string
	if insp.Config != nil {
		labels = insp.Config.Labels
	}
	return insp.ID, labels, nil
}

// Commit implements engine.Keeper (paused, like gha-scaleset's sticky
// commit). Docker copies the container's labels into the image unless the
// commit sets them, so those the container's image lacks are blanked.
func (d *Docker) Commit(ctx context.Context, id, ref string, labels map[string]string) error {
	insp, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", id, notFound(err))
	}
	_, base, err := d.ImageInfo(ctx, insp.Image)
	if err != nil {
		return err
	}
	set := map[string]string{}
	if insp.Config != nil {
		for k, v := range insp.Config.Labels {
			if bv, ok := base[k]; !ok || bv != v {
				set[k] = ""
			}
		}
	}
	for k, v := range labels {
		set[k] = v
	}
	_, err = d.c.ContainerCommit(ctx, id, container.CommitOptions{Reference: ref, Pause: true, Config: &container.Config{Labels: set}})
	if err != nil {
		return fmt.Errorf("commit %s as %s: %w", id, ref, notFound(err))
	}
	return nil
}

// RemoveImage implements engine.Keeper; images built on it go too.
func (d *Docker) RemoveImage(ctx context.Context, ref string) error {
	_, err := d.c.ImageRemove(ctx, ref, image.RemoveOptions{Force: true, PruneChildren: true})
	return notFound(err)
}

// RemoveVolume implements engine.Keeper.
func (d *Docker) RemoveVolume(ctx context.Context, name string) error {
	return notFound(d.c.VolumeRemove(ctx, name, true))
}

// namedVolumes: engine named volumes; Docker creates missing ones, and
// Remove (RemoveVolumes) keeps named ones.
func namedVolumes(vs []engine.NamedVolume) []mount.Mount {
	var out []mount.Mount
	for _, v := range vs {
		out = append(out, mount.Mount{Type: mount.TypeVolume, Source: v.Name, Target: v.Target})
	}
	return out
}
