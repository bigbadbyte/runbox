package hostrun

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// rootfs makes ref's root filesystem unpacked under Root (once per image
// id) and returns its config, the id without its "sha256:" prefix.
func (b *Backend) rootfs(ctx context.Context, ref string) (engine.ImageConfig, error) {
	ex := b.cfg.Engine.(engine.ImageExporter)
	ic, err := ex.ImageConfig(ctx, ref)
	if err != nil {
		return ic, fmt.Errorf("image %s: %w", ref, err)
	}
	ic.ID = strings.TrimPrefix(ic.ID, "sha256:")
	if !validImageID(ic.ID) {
		return ic, fmt.Errorf("image %s: id %q is not a sha256 digest", ref, ic.ID)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cfg.Root.HasImage(ic.ID) {
		return ic, nil
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(ex.ExportImage(ctx, ref, pw)) }()
	err = b.cfg.Root.UnpackImage(ic.ID, pr)
	pr.CloseWithError(err)
	if err != nil {
		return ic, fmt.Errorf("unpack %s: %w", ref, err)
	}
	return ic, nil
}
