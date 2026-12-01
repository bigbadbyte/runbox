package engine

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/inventory"
)

// List implements sandbox.Inventory: owner's containers of this backend,
// running or not. Held when another live process holds one.
func (b *Backend) List(ctx context.Context, owner string) ([]sandbox.Info, error) {
	states, err := b.cfg.Engine.List(ctx, map[string]string{
		LabelManaged: "true", LabelOwner: owner, LabelBackend: b.cfg.Name,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: list: %w", b.cfg.Name, err)
	}
	var out []sandbox.Info
	for _, st := range states {
		if !b.ours(st, owner) {
			continue // an adapter that ignored the filter, or a renamed container
		}
		l, id := st.Labels, st.Name
		out = append(out, sandbox.Info{
			ID: id, Owner: owner, Name: l[LabelName], Labels: userLabels(l),
			Running: st.Running, Held: b.holder(id, l).HeldByOther(),
		})
	}
	return out, nil
}

// Adopt implements sandbox.Inventory: a handle to owner's container, now
// held by this process (recorded in a claim file).
func (b *Backend) Adopt(ctx context.Context, id, owner string) (sandbox.Sandbox, error) {
	if !inventory.SafeID(id) {
		return nil, fmt.Errorf("%w: %q", sandbox.ErrNotFound, id)
	}
	st, err := b.cfg.Engine.Inspect(ctx, id)
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
		}
		return nil, fmt.Errorf("inspect %s: %w", id, err)
	}
	if !b.ours(st, owner) {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrForeign, id)
	}
	if err := b.claim(id, owner, st.Labels[LabelName]); err != nil {
		return nil, err
	}
	c := b.handle(id)
	c.stopped = !st.Running
	return c, nil
}

// ours: st is a managed container of this backend and owner, under the
// name the driver gives it.
func (b *Backend) ours(st State, owner string) bool {
	l := st.Labels
	return owner != "" && l[LabelManaged] == "true" && l[LabelBackend] == b.cfg.Name && l[LabelOwner] == owner &&
		st.Name == b.containerName(owner, l[LabelName])
}

// holder is the record of the process holding container id: the last
// adopter's claim file, else the creator named in the label.
func (b *Backend) holder(id string, labels map[string]string) inventory.Record {
	if r, err := inventory.Read(b.claimPath(id)); err == nil {
		return r
	}
	return parseHolder(labels[LabelHolder])
}

func (b *Backend) claimPath(id string) string { return filepath.Join(b.cfg.StateDir, id+".json") }

func (b *Backend) claim(id, owner, name string) error {
	if err := os.MkdirAll(b.cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("claim %s: %w", id, err)
	}
	return inventory.Write(b.claimPath(id), inventory.Record{ID: id, Owner: owner, Name: name}.Claim())
}

func (b *Backend) dropClaim(id string) { _ = os.Remove(b.claimPath(id)) }

// selfHolder encodes this process for LabelHolder.
func selfHolder() string {
	pid, start, ns := inventory.Self()
	return strconv.Itoa(pid) + "/" + strconv.FormatUint(start, 10) + "/" + ns
}

// parseHolder decodes LabelHolder. Anything unreadable is an untracked
// record, which counts as held (nothing is reaped).
func parseHolder(s string) inventory.Record {
	parts := strings.SplitN(s, "/", 3)
	if len(parts) != 3 {
		return inventory.Record{}
	}
	pid, err1 := strconv.Atoi(parts[0])
	start, err2 := strconv.ParseUint(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		return inventory.Record{}
	}
	return inventory.Record{PID: pid, Start: start, PIDNS: parts[2]}
}

// userLabels returns Spec.Labels from the container's labels.
func userLabels(l map[string]string) map[string]string {
	var out map[string]string
	for k, v := range l {
		if key, ok := strings.CutPrefix(k, LabelUserPrefix); ok && v != "" { // "" = blanked by a kept image
			if out == nil {
				out = map[string]string{}
			}
			out[key] = v
		}
	}
	return out
}
