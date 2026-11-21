package docker

import (
	"context"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
)

// Runner image version labels (image/Dockerfile).
const (
	LabelRunnerVersion  = "io.bbb.gha-scaleset.runner-version"
	LabelRunnerRevision = "io.bbb.gha-scaleset.runner-revision"
	labelOCIVersion     = "org.opencontainers.image.version"
	labelOCIRevision    = "org.opencontainers.image.revision"
)

// ImageInfo implements runtime.ImageInspector: the container's image
// reference and ID, and the image's version labels. Images from before
// 0.21.1 have only the OCI labels of a release build (or none).
func (d *Docker) ImageInfo(ctx context.Context, id string) (runtime.ImageInfo, error) {
	c, err := d.c.ContainerInspect(ctx, id)
	if err != nil {
		return runtime.ImageInfo{}, err
	}
	out := runtime.ImageInfo{ID: c.Image}
	var labels map[string]string
	if c.Config != nil {
		out.Ref, labels = c.Config.Image, c.Config.Labels
	}
	out.Version = first(labels, LabelRunnerVersion, labelOCIVersion)
	out.Revision = first(labels, LabelRunnerRevision, labelOCIRevision)
	return out, nil
}

// first: the first non-empty label of keys.
func first(labels map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := labels[k]; v != "" {
			return v
		}
	}
	return ""
}
