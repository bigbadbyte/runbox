package host

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/proc"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/safefs"
)

// jail is one sandbox: a mounted jail directory. Every Exec runs a new
// process tree in it.
type jail struct {
	b    *Backend
	spec sandbox.Spec
	dir  string
	m    *mounter

	mu      sync.Mutex
	procs   proc.Group
	stopped bool
	removed bool
	done    chan struct{}
}

func newJail(b *Backend, s sandbox.Spec, dir string) *jail {
	return &jail{b: b, spec: s, dir: dir, m: &mounter{jail: dir, log: b.log}, done: make(chan struct{})}
}

// ID implements sandbox.Sandbox: the jail directory's name.
func (j *jail) ID() string { return filepath.Base(j.dir) }

// Dir returns the jail directory on the host.
func (j *jail) Dir() string { return j.dir }

// Exec implements sandbox.Sandbox. stderr goes to p.Stderr, or into
// p.Stdout when that is nil (one merged stream). Signalling the process signals unshare; when unshare
// dies its child (PID 1 of the jail's namespace) is killed (--kill-child),
// which ends every process in the jail.
func (j *jail) Exec(ctx context.Context, p sandbox.ProcessSpec) (sandbox.Process, error) {
	if err := sandbox.CheckFeatures(Name, features, sandbox.ProcessFeatures(p)); err != nil {
		return nil, err
	}
	if len(p.Args) == 0 {
		return nil, fmt.Errorf("%w: no command", sandbox.ErrInvalidSpec)
	}
	if err := checkCommandName(p.Args[0]); err != nil {
		return nil, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.removed {
		return nil, sandbox.ErrRemoved
	}
	if j.stopped {
		return nil, sandbox.ErrStopped
	}
	writeFiles(j.b.log, j.dir, p.Files)
	cmd, err := j.b.launch(ctx, launch{jail: j.dir, isoNet: j.spec.EffectiveNetwork() == sandbox.NetworkNone, args: p.Args})
	if err != nil {
		return nil, err
	}
	out := p.Stdout
	if out == nil {
		out = io.Discard
	}
	errw := p.Stderr
	if errw == nil {
		errw = out
	}
	cmd.Env, cmd.Dir, cmd.Stdin, cmd.Stdout, cmd.Stderr = p.Env, "/", nil, out, errw
	return j.procs.Start(cmd)
}

// Wait implements sandbox.Sandbox: a jail has no init process, so it
// returns once the jail is stopped or removed.
func (j *jail) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	select {
	case <-j.done:
		return sandbox.ExitStatus{}, nil
	case <-ctx.Done():
		return sandbox.ExitStatus{}, ctx.Err()
	}
}

// Stop implements sandbox.Sandbox: no new processes; running ones get
// SIGTERM, then SIGKILL after grace.
func (j *jail) Stop(ctx context.Context, grace time.Duration) error {
	j.mu.Lock()
	if j.removed {
		j.mu.Unlock()
		return sandbox.ErrRemoved
	}
	j.stopLocked()
	j.mu.Unlock()
	proc.Terminate(ctx, j.procs.Running(), grace)
	return nil
}

// stopLocked marks the jail stopped.
func (j *jail) stopLocked() {
	if !j.stopped {
		j.stopped = true
		close(j.done)
	}
}

// Remove implements sandbox.Sandbox: it kills what still runs, unmounts
// and removes the jail. If unmounting cannot be verified the directory is
// left in place and the error returned. Idempotent.
func (j *jail) Remove(ctx context.Context) error {
	j.mu.Lock()
	if j.removed {
		j.mu.Unlock()
		return nil
	}
	j.stopLocked()
	j.removed = true
	j.mu.Unlock()
	proc.Terminate(ctx, j.procs.Running(), 0)
	return j.teardown()
}

// teardown unmounts the recorded mounts and removes the jail through the
// guard, which re-checks the real mount table and devices first.
func (j *jail) teardown() error {
	mounts := safefs.Fault(FaultStage, j.dir, j.m.mounts)
	for _, mp := range safefs.UnmountList(mounts) {
		j.b.log.Warn("jail: unmount failed", "mount", mp)
	}
	return j.b.guard.Teardown(j.dir)
}
