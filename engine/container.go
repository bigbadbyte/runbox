package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// containerSandbox is one engine container. Its id is the container name.
type containerSandbox struct {
	b  *Backend
	id string

	mu      sync.Mutex
	stopped bool
	removed bool
}

var _ sandbox.Sandbox = (*containerSandbox)(nil)

func (b *Backend) handle(name string) *containerSandbox { return &containerSandbox{b: b, id: name} }

// ID implements sandbox.Sandbox.
func (c *containerSandbox) ID() string { return c.id }

// Exec implements sandbox.Sandbox: stdout and stderr stay separate.
func (c *containerSandbox) Exec(ctx context.Context, p sandbox.ProcessSpec) (sandbox.Process, error) {
	if err := sandbox.CheckFeatures(c.b.cfg.Name, c.b.feats, sandbox.ProcessFeatures(p)); err != nil {
		return nil, err
	}
	if len(p.Args) == 0 {
		return nil, fmt.Errorf("%w: no command", sandbox.ErrInvalidSpec)
	}
	if err := c.usable(); err != nil {
		return nil, err
	}
	return c.b.cfg.Engine.Exec(ctx, c.id, ExecSpec{
		Args: p.Args, Env: p.Env, Stdin: p.Stdin, Stdout: orDiscard(p.Stdout), Stderr: orDiscard(p.Stderr),
	})
}

func (c *containerSandbox) usable() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.removed:
		return sandbox.ErrRemoved
	case c.stopped:
		return sandbox.ErrStopped
	}
	return nil
}

// Wait implements sandbox.Sandbox: the init process's exit code.
func (c *containerSandbox) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	code, err := c.b.cfg.Engine.Wait(ctx, c.id)
	if errors.Is(err, ErrNotFound) {
		return sandbox.ExitStatus{Code: -1}, nil
	}
	if err != nil {
		return sandbox.ExitStatus{}, err
	}
	return sandbox.ExitStatus{Code: code}, nil
}

// Stop implements sandbox.Sandbox.
func (c *containerSandbox) Stop(ctx context.Context, grace time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return sandbox.ErrRemoved
	}
	if err := c.b.owned(ctx, c.id); err != nil {
		if errors.Is(err, sandbox.ErrNotFound) {
			c.stopped = true
			return nil
		}
		return err
	}
	if err := c.b.cfg.Engine.Stop(ctx, c.id, grace); err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("stop %s: %w", c.id, err)
	}
	c.stopped = true
	return nil
}

// Remove implements sandbox.Sandbox; idempotent. A container that is not
// the owner's (a name reused by someone else) is never removed. A kept
// sandbox's state is saved first; if that fails, nothing is removed.
func (c *containerSandbox) Remove(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return nil
	}
	st, err := c.b.ownedState(ctx, c.id)
	if err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		return err
	}
	if err == nil {
		if err := c.b.keepState(ctx, st); err != nil {
			return err
		}
		if err := c.b.cfg.Engine.Remove(ctx, c.id); err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("remove %s: %w", c.id, err)
		}
	}
	c.b.dropClaim(c.id)
	c.removed, c.stopped = true, true
	return nil
}

// ReadFile implements sandbox.FileReader when the engine can copy files
// out (engine.FileReader); otherwise it reports ErrUnsupported. Only the
// owner's own container is read.
func (c *containerSandbox) ReadFile(ctx context.Context, path string) ([]byte, error) {
	fr, ok := c.b.cfg.Engine.(FileReader)
	if !ok {
		return nil, fmt.Errorf("%w: %s can't read files", sandbox.ErrUnsupported, c.b.cfg.Name)
	}
	c.mu.Lock()
	removed := c.removed
	c.mu.Unlock()
	if removed {
		return nil, sandbox.ErrRemoved
	}
	if err := c.b.owned(ctx, c.id); err != nil {
		return nil, err
	}
	return fr.ReadFile(ctx, c.id, path)
}

// InitPid implements sandbox.Pider when the engine can tell (engine.Pider);
// otherwise ErrUnsupported. Only the owner's own container is asked.
func (c *containerSandbox) InitPid(ctx context.Context) (int, error) {
	p, ok := c.b.cfg.Engine.(Pider)
	if !ok {
		return 0, fmt.Errorf("%w: %s can't report init pids", sandbox.ErrUnsupported, c.b.cfg.Name)
	}
	if err := c.usable(); err != nil {
		return 0, err
	}
	if err := c.b.owned(ctx, c.id); err != nil {
		return 0, err
	}
	return p.Pid(ctx, c.id)
}

// owned checks that container id is a managed container of this backend
// (ErrNotFound if it is gone, ErrForeign otherwise).
func (b *Backend) owned(ctx context.Context, id string) error {
	_, err := b.ownedState(ctx, id)
	return err
}

// ownedState is owned that also returns the container's state.
func (b *Backend) ownedState(ctx context.Context, id string) (State, error) {
	st, err := b.cfg.Engine.Inspect(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return st, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	if err != nil {
		return st, fmt.Errorf("inspect %s: %w", id, err)
	}
	if st.Name != id || !b.ours(st, st.Labels[LabelOwner]) {
		return st, fmt.Errorf("%w: %s is not a sandbox container of %s", sandbox.ErrForeign, id, b.cfg.Name)
	}
	return st, nil
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}
