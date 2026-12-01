package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// Labels of a kept sandbox (sandbox.Spec.Keep): its container carries the
// key and the id of the image it was started on; the kept image carries
// that id as well, so a later sandbox only starts from it while the base
// image is the same.
const (
	LabelKeep     = "io.bbb.sandbox.keep"
	LabelKeepBase = "io.bbb.sandbox.keep-base"
)

// DefaultKeepPrefix names kept images and volumes when Options.KeepPrefix
// is empty.
const DefaultKeepPrefix = "sandbox-keep"

// keepRef is the image a key's root filesystem is kept in. Names carry the
// owner: one owner never starts from another's state.
func (b *Backend) keepRef(owner, key string) string {
	return b.cfg.KeepPrefix + "/" + owner + "." + key + ":latest"
}

func (b *Backend) keepVolume(owner, key, name string) string {
	return b.cfg.KeepPrefix + "-" + owner + "." + key + "-" + name
}

func (b *Backend) keeper() (Keeper, error) {
	k, ok := b.cfg.Engine.(Keeper)
	if !ok {
		return nil, fmt.Errorf("%w: %s: the engine can't keep state", sandbox.ErrUnsupported, b.cfg.Name)
	}
	return k, nil
}

// keepStart points c at the key's kept image when it was built on c's
// image, else drops the stale state; then labels c and adds the volumes.
func (b *Backend) keepStart(ctx context.Context, c *Container, owner string, k sandbox.Keep) error {
	kp, err := b.keeper()
	if err != nil {
		return err
	}
	base, _, err := kp.ImageInfo(ctx, c.Image)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", c.Image, err)
	}
	ref := b.keepRef(owner, k.Key)
	_, labels, err := kp.ImageInfo(ctx, ref)
	switch {
	case err == nil && labels[LabelKeepBase] == base:
		c.Image = ref
	case err == nil: // kept on another image: start over
		if err := b.reset(ctx, kp, owner, k); err != nil {
			return err
		}
	case !errors.Is(err, ErrNotFound):
		return fmt.Errorf("inspect %s: %w", ref, err)
	}
	c.Labels[LabelKeep], c.Labels[LabelKeepBase] = k.Key, base
	for _, v := range k.Volumes {
		c.Volumes = append(c.Volumes, NamedVolume{Name: b.keepVolume(owner, k.Key, v.Name), Target: v.Target})
	}
	return nil
}

// keepState saves a kept container's root filesystem before removal, with
// the base label (the Keeper keeps the container's other labels out).
func (b *Backend) keepState(ctx context.Context, st State) error {
	key := st.Labels[LabelKeep]
	if key == "" {
		return nil
	}
	kp, err := b.keeper()
	if err != nil {
		return err
	}
	ref := b.keepRef(st.Labels[LabelOwner], key)
	if err := kp.Commit(ctx, st.Name, ref, map[string]string{LabelKeepBase: st.Labels[LabelKeepBase]}); err != nil {
		return fmt.Errorf("keep state of %s: %w", st.Name, err)
	}
	return nil
}

// Reset drops owner's kept state k (the image and k's volumes), so the next
// sandbox with k.Key starts over. Missing parts are fine. The caller makes
// sure no sandbox uses the key meanwhile.
func (b *Backend) Reset(ctx context.Context, owner string, k sandbox.Keep) error {
	s := sandbox.Spec{Owner: owner, Name: "reset", Keep: k}
	if err := s.Validate(); err != nil {
		return err
	}
	kp, err := b.keeper()
	if err != nil {
		return err
	}
	return b.reset(ctx, kp, owner, k)
}

func (b *Backend) reset(ctx context.Context, kp Keeper, owner string, k sandbox.Keep) error {
	if err := kp.RemoveImage(ctx, b.keepRef(owner, k.Key)); err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%s: reset %s: %w", b.cfg.Name, k.Key, err)
	}
	for _, v := range k.Volumes {
		if err := kp.RemoveVolume(ctx, b.keepVolume(owner, k.Key, v.Name)); err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("%s: reset %s: %w", b.cfg.Name, k.Key, err)
		}
	}
	return nil
}
