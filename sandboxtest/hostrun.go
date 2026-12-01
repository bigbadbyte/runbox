package sandboxtest

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"slices"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

var (
	_ engine.ImageExporter = (*Engine)(nil)
	_ engine.Networker     = (*Engine)(nil)
)

// fakeNetwork is an engine network of the fake Engine.
type fakeNetwork struct {
	gw     netip.Addr
	prefix int
	next   netip.Addr
}

// SetNetwork defines network name; containers Run on it then get the
// addresses after gw, in order.
func (e *Engine) SetNetwork(name string, gw netip.Addr, prefixLen int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.networks == nil {
		e.networks = map[string]*fakeNetwork{}
	}
	e.networks[name] = &fakeNetwork{gw: gw, prefix: prefixLen, next: gw}
}

// address gives container c its address on its network, if defined; the
// caller holds e.mu.
func (e *Engine) address(c *fakeContainer, network string) {
	n, ok := e.networks[network]
	if !ok {
		return
	}
	n.next = n.next.Next()
	c.network, c.ip = network, n.next
}

// ImageConfig implements engine.ImageExporter: an image put, committed or
// ensured; any other ref is ErrNotFound ("imageconfig" in Errs fails it).
func (e *Engine) ImageConfig(_ context.Context, ref string) (engine.ImageConfig, error) {
	if err := e.err("imageconfig"); err != nil {
		return engine.ImageConfig{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	img, ok := e.images[ref]
	if !ok {
		return engine.ImageConfig{}, fmt.Errorf("%w: image %s", engine.ErrNotFound, ref)
	}
	return engine.ImageConfig{ID: img.ID, Env: slices.Clone(img.Env), Entrypoint: slices.Clone(img.Entrypoint),
		Cmd: slices.Clone(img.Cmd), Labels: maps.Clone(img.Labels)}, nil
}

// ExportImage implements engine.ImageExporter: writes the image's Tar
// ("export" in Errs fails it). Exports counts the calls.
func (e *Engine) ExportImage(_ context.Context, ref string, w io.Writer) error {
	if err := e.err("export"); err != nil {
		return err
	}
	e.mu.Lock()
	img, ok := e.images[ref]
	if ok {
		e.exports++
	}
	e.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: image %s", engine.ErrNotFound, ref)
	}
	_, err := io.Copy(w, bytes.NewReader(img.Tar))
	return err
}

// Exports is how many times ExportImage streamed an image.
func (e *Engine) Exports() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.exports
}

// ContainerIP implements engine.Networker ("ip" in Errs fails it).
func (e *Engine) ContainerIP(_ context.Context, id, network string) (netip.Addr, error) {
	if err := e.err("ip"); err != nil {
		return netip.Addr{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	c, err := e.find(id)
	if err != nil {
		return netip.Addr{}, err
	}
	if c.network != network || !c.ip.IsValid() {
		return netip.Addr{}, fmt.Errorf("container %s has no address on network %s", id, network)
	}
	return c.ip, nil
}

// NetworkConfig implements engine.Networker ("netconfig" in Errs fails it).
func (e *Engine) NetworkConfig(_ context.Context, network string) (netip.Addr, int, error) {
	if err := e.err("netconfig"); err != nil {
		return netip.Addr{}, 0, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	n, ok := e.networks[network]
	if !ok {
		return netip.Addr{}, 0, fmt.Errorf("%w: network %s", engine.ErrNotFound, network)
	}
	return n.gw, n.prefix, nil
}
