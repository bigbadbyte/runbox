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
// the owner's (a name reused by someone else) is never removed.
func (c *containerSandbox) Remove(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return nil
	}
	err := c.b.owned(ctx, c.id)
	if err != nil && !errors.Is(err, sandbox.ErrNotFound) {
		return err
	}
	if err == nil {
		if err := c.b.cfg.Engine.Remove(ctx, c.id); err != nil && !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("remove %s: %w", c.id, err)
		}
	}
	c.b.dropClaim(c.id)
	c.removed, c.stopped = true, true
	return nil
}

// owned checks that container id is a managed container of this backend
// (ErrNotFound if it is gone, ErrForeign otherwise).
func (b *Backend) owned(ctx context.Context, id string) error {
	st, err := b.cfg.Engine.Inspect(ctx, id)
	if errors.Is(err, ErrNotFound) {
		return fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", id, err)
	}
	if st.Name != id || !b.ours(st, st.Labels[LabelOwner]) {
		return fmt.Errorf("%w: %s is not a sandbox container of %s", sandbox.ErrForeign, id, b.cfg.Name)
	}
	return nil
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}
