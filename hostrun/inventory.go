package hostrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/inventory"
)

// List implements sandbox.Inventory: owner's holders of this backend.
// Running: the holder runs and so does the sandbox's unit.
func (b *Backend) List(ctx context.Context, owner string) ([]sandbox.Info, error) {
	states, err := b.cfg.Engine.List(ctx, map[string]string{
		engine.LabelManaged: "true", engine.LabelOwner: owner, engine.LabelBackend: Name,
	})
	if err != nil {
		return nil, fmt.Errorf("%s: list: %w", Name, err)
	}
	var out []sandbox.Info
	for _, st := range states {
		if !b.ours(st, owner) {
			continue
		}
		l, id := st.Labels, st.Name
		out = append(out, sandbox.Info{
			ID: id, Owner: owner, Name: l[engine.LabelName], Labels: userLabels(l),
			Running: st.Running && b.cfg.Root.UnitActive(b.unit(st.ID)), Held: b.holderRecord(id, l).HeldByOther(),
		})
	}
	return out, nil
}

// Adopt implements sandbox.Inventory: a handle to owner's sandbox, now
// held by this process (recorded in a claim file).
func (b *Backend) Adopt(ctx context.Context, id, owner string) (sandbox.Sandbox, error) {
	if !inventory.SafeID(id) {
		return nil, fmt.Errorf("%w: %q", sandbox.ErrNotFound, id)
	}
	st, err := b.cfg.Engine.Inspect(ctx, id)
	if err != nil {
		if errors.Is(err, engine.ErrNotFound) {
			return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
		}
		return nil, fmt.Errorf("inspect %s: %w", id, err)
	}
	if !b.ours(st, owner) {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrForeign, id)
	}
	if err := b.claim(id, owner, st.Labels[engine.LabelName]); err != nil {
		return nil, err
	}
	h := b.handle(id)
	h.stopped = !st.Running || !b.cfg.Root.UnitActive(b.unit(st.ID))
	return h, nil
}

// ours: st is a holder of this backend and owner, under the name the
// backend gives it.
func (b *Backend) ours(st engine.State, owner string) bool {
	l := st.Labels
	return owner != "" && l[engine.LabelManaged] == "true" && l[engine.LabelBackend] == Name &&
		l[engine.LabelOwner] == owner && st.Name == b.holderName(owner, l[engine.LabelName])
}

// holderRecord: the last adopter's claim file, else the creator named in
// the label.
func (b *Backend) holderRecord(id string, labels map[string]string) inventory.Record {
	if r, err := inventory.Read(b.claimPath(id)); err == nil {
		return r
	}
	return parseHolder(labels[engine.LabelHolder])
}

func (b *Backend) claimPath(id string) string { return filepath.Join(b.cfg.StateDir, id+".json") }

func (b *Backend) claim(id, owner, name string) error {
	if err := os.MkdirAll(b.cfg.StateDir, 0o700); err != nil {
		return fmt.Errorf("claim %s: %w", id, err)
	}
	return inventory.Write(b.claimPath(id), inventory.Record{ID: id, Owner: owner, Name: name}.Claim())
}

func (b *Backend) dropClaim(id string) { _ = os.Remove(b.claimPath(id)) }

// selfHolder encodes this process for engine.LabelHolder.
func selfHolder() string {
	pid, start, ns := inventory.Self()
	return strconv.Itoa(pid) + "/" + strconv.FormatUint(start, 10) + "/" + ns
}

// parseHolder decodes engine.LabelHolder; unreadable = held.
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

// userLabels returns Spec.Labels from the holder's labels.
func userLabels(l map[string]string) map[string]string {
	var out map[string]string
	for k, v := range l {
		if key, ok := strings.CutPrefix(k, engine.LabelUserPrefix); ok {
			if out == nil {
				out = map[string]string{}
			}
			out[key] = v
		}
	}
	return out
}
