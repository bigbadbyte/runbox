package runc

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/proc"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/safefs"
)

// pollInterval is how often Wait and Stop check the container state.
var pollInterval = 100 * time.Millisecond

// Container is one runc sandbox. It implements sandbox.Sandbox.
type Container struct {
	b    *Backend
	spec sandbox.Spec
	id   string

	mu       sync.Mutex
	dir      string   // bundle directory ("" once removed)
	stateDir string   // runtime --root
	mounts   []string // bundle tmpfs, image overlay; unmounted in reverse
	started  bool
	stopped  bool
	removed  bool
	procs    proc.Group
}

var _ sandbox.Sandbox = (*Container)(nil)

func newContainer(b *Backend, s sandbox.Spec, id string) *Container {
	return &Container{b: b, spec: s, id: id}
}

// ID implements sandbox.Sandbox: the runtime's container id.
func (c *Container) ID() string { return c.id }

// Dir returns the bundle directory ("" once removed).
func (c *Container) Dir() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dir
}

// Started reports whether the runtime has been started.
func (c *Container) Started() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.started
}

// Start runs the provisioned bundle detached. A second call is a no-op.
func (c *Container) Start(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return sandbox.ErrRemoved
	}
	if c.started {
		return nil
	}
	if err := c.b.run(ctx, c.stateDir, c.dir, c.id); err != nil {
		return err
	}
	c.started = true
	return nil
}

// Exec implements sandbox.Sandbox: `runtime exec` in the running container,
// with separate stdout and stderr and an optional stdin.
func (c *Container) Exec(ctx context.Context, p sandbox.ProcessSpec) (sandbox.Process, error) {
	if err := sandbox.CheckFeatures(Name, features, sandbox.ProcessFeatures(p)); err != nil {
		return nil, err
	}
	if len(p.Args) == 0 {
		return nil, fmt.Errorf("%w: no command", sandbox.ErrInvalidSpec)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.removed:
		return nil, sandbox.ErrRemoved
	case c.stopped:
		return nil, sandbox.ErrStopped
	case !c.started:
		return nil, fmt.Errorf("sandbox %s not started", c.id)
	}
	args := []string{"--root", c.stateDir, "exec", "--cwd", "/"}
	for _, e := range p.Env {
		args = append(args, "--env", e)
	}
	cmd := c.b.command(ctx, append(append(args, c.id), p.Args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = p.Stdin, orDiscard(p.Stdout), orDiscard(p.Stderr)
	return c.procs.Start(cmd)
}

func orDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// Wait implements sandbox.Sandbox: it returns once the init process has
// exited or the sandbox is removed. The runtime does not report the init's
// exit code for a detached container, so Code is -1.
func (c *Container) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	for {
		c.mu.Lock()
		gone, root := c.removed || !c.started, c.stateDir
		c.mu.Unlock()
		// The state query must not die with ctx: a killed query would read
		// as "exited".
		if gone || !c.b.running(context.WithoutCancel(ctx), root, c.id) {
			return sandbox.ExitStatus{Code: -1}, nil
		}
		select {
		case <-ctx.Done():
			return sandbox.ExitStatus{}, ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// Stop implements sandbox.Sandbox: exec'd processes and the init get
// SIGTERM, then SIGKILL after grace. Later Execs fail with ErrStopped.
func (c *Container) Stop(ctx context.Context, grace time.Duration) error {
	c.mu.Lock()
	if c.removed {
		c.mu.Unlock()
		return sandbox.ErrRemoved
	}
	c.stopped = true
	started, root := c.started, c.stateDir
	c.mu.Unlock()
	proc.Terminate(ctx, c.procs.Running(), grace)
	if !started {
		return nil
	}
	c.b.kill(ctx, root, c.id, syscall.SIGTERM)
	wctx, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	if _, err := c.Wait(wctx); err != nil && c.b.running(ctx, root, c.id) {
		c.b.kill(ctx, root, c.id, syscall.SIGKILL)
	}
	return nil
}

// Remove implements sandbox.Sandbox: it kills what still runs, deletes the
// container, unmounts and removes the bundle. If unmounting cannot be
// verified the bundle is left in place and the error returned. Idempotent.
func (c *Container) Remove(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.removed {
		return nil
	}
	c.removed, c.stopped = true, true
	proc.Terminate(ctx, c.procs.Running(), 0)
	if c.started {
		c.b.delete(ctx, c.stateDir, c.id)
		c.started = false
	}
	err := c.teardown()
	c.b.release(c.id)
	return err
}

// teardown unmounts the recorded mounts and removes the bundle through the
// guard, which re-checks the real mount table and devices first.
func (c *Container) teardown() error {
	if c.dir == "" {
		return nil
	}
	mounts := safefs.Fault(FaultStage, c.dir, c.mounts)
	for _, mp := range safefs.UnmountList(mounts) {
		c.b.cfg.Logger.Warn("runc: unmount failed", "mount", mp)
	}
	c.mounts = nil
	if err := c.b.guard.Teardown(c.dir); err != nil {
		return fmt.Errorf("cleanup bundle: %w", err)
	}
	c.dir = ""
	return nil
}

// stateFile is where the detached run's output goes (see Backend.run).
func stateFile(stateDir, name string) string { return filepath.Join(stateDir, name) }
