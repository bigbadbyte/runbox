package host

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/inventory"
)

// ownerFile is the owner record at the top of each jail directory. It lets a
// restarted caller find its jails: unshare has no parent-death signal, so a
// jail's directory and mounts outlive the process that made it.
const ownerFile = ".sandbox-owner.json"

// ownerRecordPath is where a jail's owner record lives; a seam for tests.
var ownerRecordPath = func(dir string) string { return filepath.Join(dir, ownerFile) }

// writeOwner records who made the jail, and which process holds it.
func (j *jail) writeOwner() error {
	pid, start, ns := inventory.Self()
	return inventory.Write(ownerRecordPath(j.dir), inventory.Record{
		ID: j.ID(), Owner: j.spec.Owner, Name: j.spec.Name, Labels: j.spec.Labels,
		Network: string(j.spec.EffectiveNetwork()), PID: pid, Start: start, PIDNS: ns,
	})
}

// List implements sandbox.Inventory: the jails under the temp dir whose
// owner record names owner. Running is false once the process that made a
// jail is gone; such a jail is left over and can be adopted and removed.
// A jail directory without a readable record is skipped.
func (b *Backend) List(_ context.Context, owner string) ([]sandbox.Info, error) {
	names, err := inventory.Entries(b.tmp, b.prefix)
	if err != nil {
		return nil, fmt.Errorf("list jails: %w", err)
	}
	var out []sandbox.Info
	for _, name := range names {
		r, err := inventory.Read(ownerRecordPath(filepath.Join(b.tmp, name)))
		if err != nil || r.Owner != owner || r.ID != name {
			continue
		}
		out = append(out, sandbox.Info{ID: r.ID, Owner: r.Owner, Name: r.Name, Labels: r.Labels, Running: r.Alive(), Held: r.HeldByOther()})
	}
	return out, nil
}

// Adopt implements sandbox.Inventory: a handle to an existing jail of
// owner. Removing it tears the jail down through the guard, which reads the
// real mount table, so the mounts need not be known.
func (b *Backend) Adopt(_ context.Context, id, owner string) (sandbox.Sandbox, error) {
	dir := filepath.Join(b.tmp, id)
	if !inventory.SafeID(id) || b.guard.Validate(dir) != nil {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	r, err := inventory.Read(ownerRecordPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	if err != nil {
		return nil, err
	}
	if r.Owner != owner {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrForeign, id)
	}
	spec := sandbox.Spec{Owner: r.Owner, Name: r.Name, Labels: r.Labels, Network: sandbox.Network(r.Network)}
	return newJail(b, spec, dir), nil
}
