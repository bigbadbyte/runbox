package runc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/inventory"
)

// ownerFile is the owner record in each bundle directory, next to
// config.json. It lets a restarted caller find its containers: they run
// detached and outlive the process that started them. The record names the
// process holding the container (its creator, or the last to adopt it), so
// a second caller with the same owner leaves it alone while that runs.
const ownerFile = "owner.json"

func (c *Container) writeOwner() error {
	s := c.spec
	return inventory.Write(filepath.Join(c.dir, ownerFile), inventory.Record{
		ID: c.id, Owner: s.Owner, Name: s.Name, Labels: s.Labels, Network: string(s.EffectiveNetwork()),
	}.Claim())
}

// bundle is one bundle directory found on disk, with its owner record.
type bundle struct {
	dir string
	rec inventory.Record
}

// bundles returns the bundle directories under the temp dir that carry a
// readable owner record. Directories without one are skipped.
func (b *Backend) bundles() ([]bundle, error) {
	names, err := inventory.Entries(b.cfg.TempDir, b.cfg.Prefix)
	if err != nil {
		return nil, fmt.Errorf("list bundles: %w", err)
	}
	var out []bundle
	for _, name := range names {
		dir := filepath.Join(b.cfg.TempDir, name)
		r, err := inventory.Read(filepath.Join(dir, ownerFile))
		if err != nil || !strings.HasPrefix(name, b.cfg.Prefix+r.ID+"-") {
			continue
		}
		out = append(out, bundle{dir: dir, rec: r})
	}
	return out, nil
}

// List implements sandbox.Inventory: owner's containers, running or not;
// Held when another live process holds one.
func (b *Backend) List(ctx context.Context, owner string) ([]sandbox.Info, error) {
	found, err := b.bundles()
	if err != nil {
		return nil, err
	}
	var out []sandbox.Info
	for _, f := range found {
		if f.rec.Owner != owner {
			continue
		}
		r := f.rec
		running := b.running(ctx, filepath.Join(f.dir, "state"), r.ID)
		out = append(out, sandbox.Info{ID: r.ID, Owner: r.Owner, Name: r.Name, Labels: r.Labels, Running: running, Held: r.HeldByOther()})
	}
	return out, nil
}

// Adopt implements sandbox.Inventory: a handle to an existing container of
// owner, now held by this process. Removing it deletes the container and
// tears the bundle down through the guard, which reads the real mount table.
func (b *Backend) Adopt(ctx context.Context, id, owner string) (sandbox.Sandbox, error) {
	if !inventory.SafeID(id) {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	found, err := b.bundles()
	if err != nil {
		return nil, err
	}
	for _, f := range found {
		if f.rec.ID != id {
			continue
		}
		if f.rec.Owner != owner {
			return nil, fmt.Errorf("%w: %s", sandbox.ErrForeign, id)
		}
		return b.adopt(f)
	}
	return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
}

func (b *Backend) adopt(f bundle) (*Container, error) {
	r := f.rec
	if err := inventory.Write(filepath.Join(f.dir, ownerFile), r.Claim()); err != nil {
		return nil, err
	}
	c := newContainer(b, sandbox.Spec{Owner: r.Owner, Name: r.Name, Labels: r.Labels, Network: sandbox.Network(r.Network)}, r.ID)
	c.dir, c.stateDir = f.dir, filepath.Join(f.dir, "state")
	// The state dir exists once the runtime was run; a container that has
	// exited since still needs `delete`.
	_, err := os.Stat(c.stateDir)
	c.started = !errors.Is(err, os.ErrNotExist)
	b.mu.Lock()
	b.live[r.ID] = true
	b.mu.Unlock()
	return c, nil
}
