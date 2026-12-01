package hostrun

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// waitPoll is Wait's interval between unit checks.
var waitPoll = time.Second

// hostSandbox is one host sandbox. Its id is its holder's name (also its
// directory under runners/).
type hostSandbox struct {
	b  *Backend
	id string

	mu      sync.Mutex
	stopped bool
	removed bool
}

var (
	_ sandbox.Sandbox    = (*hostSandbox)(nil)
	_ sandbox.FileReader = (*hostSandbox)(nil)
	_ sandbox.Pider      = (*hostSandbox)(nil)
)

func (b *Backend) handle(name string) *hostSandbox { return &hostSandbox{b: b, id: name} }

// ID implements sandbox.Sandbox.
func (h *hostSandbox) ID() string { return h.id }

// Exec implements sandbox.Sandbox: unsupported (agent mode only).
func (h *hostSandbox) Exec(context.Context, sandbox.ProcessSpec) (sandbox.Process, error) {
	return nil, fmt.Errorf("%w: %s runs its init only", sandbox.ErrUnsupported, Name)
}

// Wait implements sandbox.Sandbox: until the sandbox's unit ends. The
// unit's exit code goes with it (a collected transient unit): -1.
func (h *hostSandbox) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	st, err := h.b.ownedState(ctx, h.id)
	if errors.Is(err, sandbox.ErrNotFound) {
		return sandbox.ExitStatus{Code: -1}, nil
	}
	if err != nil {
		return sandbox.ExitStatus{}, err
	}
	unit := h.b.unit(st.ID)
	t := time.NewTicker(waitPoll)
	defer t.Stop()
	for h.b.cfg.Root.UnitActive(unit) {
		select {
		case <-ctx.Done():
			return sandbox.ExitStatus{}, ctx.Err()
		case <-t.C:
		}
	}
	return sandbox.ExitStatus{Code: -1}, nil
}

// Stop implements sandbox.Sandbox: stops the unit (systemd's stop timeout
// is the grace) and the holder.
func (h *hostSandbox) Stop(ctx context.Context, grace time.Duration) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.removed {
		return sandbox.ErrRemoved
	}
	st, err := h.b.ownedState(ctx, h.id)
	if errors.Is(err, sandbox.ErrNotFound) {
		h.stopped = true
		return nil
	}
	if err != nil {
		return err
	}
	if err := h.b.cfg.Root.StopUnit(h.b.unit(st.ID)); err != nil {
		return fmt.Errorf("stop %s: %w", h.id, err)
	}
	if err := h.b.cfg.Engine.Stop(ctx, h.id, grace); err != nil && !errors.Is(err, engine.ErrNotFound) {
		return fmt.Errorf("stop holder %s: %w", h.id, err)
	}
	h.stopped = true
	return nil
}

// Remove implements sandbox.Sandbox; idempotent. Stops the unit, cleans
// the root up (a sticky one is kept first; if that fails, nothing is
// removed) and removes the holder. Another owner's holder is never
// touched.
func (h *hostSandbox) Remove(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.removed {
		return nil
	}
	st, err := h.b.ownedState(ctx, h.id)
	if err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		return err
	}
	if err == nil {
		if err := h.b.cfg.Root.StopUnit(h.b.unit(st.ID)); err != nil {
			return fmt.Errorf("stop %s: %w", h.id, err)
		}
	}
	if err := h.b.cfg.Root.CleanupRoot(h.id); err != nil {
		return fmt.Errorf("clean up %s: %w", h.id, err)
	}
	if err == nil {
		if err := h.b.cfg.Engine.Remove(ctx, h.id); err != nil && !errors.Is(err, engine.ErrNotFound) {
			return fmt.Errorf("remove holder %s: %w", h.id, err)
		}
	}
	h.b.dropClaim(h.id)
	h.removed, h.stopped = true, true
	return nil
}

// ReadFile implements sandbox.FileReader: from the sandbox's root.
func (h *hostSandbox) ReadFile(ctx context.Context, path string) ([]byte, error) {
	h.mu.Lock()
	removed := h.removed
	h.mu.Unlock()
	if removed {
		return nil, sandbox.ErrRemoved
	}
	if _, err := h.b.ownedState(ctx, h.id); err != nil {
		return nil, err
	}
	return h.b.cfg.Root.ReadFile(h.id, path)
}

// InitPid implements sandbox.Pider: a pid in the sandbox's network
// namespace (per-sandbox network metrics): the helper's recorded one with
// a user namespace, else the holder's init.
func (h *hostSandbox) InitPid(ctx context.Context) (int, error) {
	h.mu.Lock()
	gone := h.removed || h.stopped
	h.mu.Unlock()
	if gone {
		return 0, sandbox.ErrStopped
	}
	if _, err := h.b.ownedState(ctx, h.id); err != nil {
		return 0, err
	}
	if h.b.cfg.Userns {
		if pid, err := h.b.cfg.Root.NetPid(h.id); err == nil {
			return pid, nil
		}
	}
	return h.b.cfg.Engine.(engine.Pider).Pid(ctx, h.id)
}

// ownedState: holder id is a managed holder of this backend (ErrNotFound
// if it is gone, ErrForeign otherwise).
func (b *Backend) ownedState(ctx context.Context, id string) (engine.State, error) {
	st, err := b.cfg.Engine.Inspect(ctx, id)
	if errors.Is(err, engine.ErrNotFound) {
		return st, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	if err != nil {
		return st, fmt.Errorf("inspect %s: %w", id, err)
	}
	if st.Name != id || !b.ours(st, st.Labels[engine.LabelOwner]) {
		return st, fmt.Errorf("%w: %s is not a holder of %s", sandbox.ErrForeign, id, Name)
	}
	return st, nil
}
