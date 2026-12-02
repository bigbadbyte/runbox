package scaler

import (
	"context"
	"time"
)

// RunnerImage is a runner's image reference and the version the image
// declares (gha-scaleset runner_image_info; empty for images without a
// version label).
type RunnerImage struct{ Ref, Version string }

// ImageVersions reads an image's version label (Options.ImageVersion).
type ImageVersions func(ctx context.Context, ref string) string

// imageInfoTimeout bounds one image lookup.
const imageInfoTimeout = 5 * time.Second

// imageOf is ref with its version, if the scaler can look it up.
func (s *Scaler) imageOf(ctx context.Context, ref string) RunnerImage {
	if ref == "" || s.o.ImageVersion == nil {
		return RunnerImage{Ref: ref}
	}
	ictx, cancel := context.WithTimeout(context.WithoutCancel(ctx), imageInfoTimeout)
	defer cancel()
	return RunnerImage{Ref: ref, Version: s.o.ImageVersion(ictx, ref)}
}
