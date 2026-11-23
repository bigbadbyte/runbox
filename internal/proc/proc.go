// Package proc runs the host-side process behind a sandbox.Process (the
// unshare of a jail, a `runc exec`): start, reap, signal, graceful stop.
package proc

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// WaitDelay bounds how long Wait drains output after the command ended, so a
// stray process still holding an output pipe cannot hang it.
const WaitDelay = 2 * time.Second

// Process is one started command. It implements sandbox.Process.
type Process struct {
	cmd  *exec.Cmd
	done chan struct{}
	st   sandbox.ExitStatus
	err  error
}

var _ sandbox.Process = (*Process)(nil)

// Start starts cmd and reaps it in the background; onExit (may be nil) runs
// after the exit status is recorded.
func Start(cmd *exec.Cmd, onExit func(*Process)) (*Process, error) {
	cmd.WaitDelay = WaitDelay
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start %s: %w", cmd.Path, err)
	}
	p := &Process{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.st, p.err = ExitCode(cmd.Wait())
		close(p.done)
		if onExit != nil {
			onExit(p)
		}
	}()
	return p, nil
}

// Done is closed once the process has exited and its output is flushed.
func (p *Process) Done() <-chan struct{} { return p.done }

// Wait implements sandbox.Process.
func (p *Process) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	select {
	case <-p.done:
		return p.st, p.err
	case <-ctx.Done():
		return sandbox.ExitStatus{}, ctx.Err()
	}
}

// Signal implements sandbox.Process; os.ErrProcessDone once it has exited.
func (p *Process) Signal(sig os.Signal) error {
	select {
	case <-p.done:
		return os.ErrProcessDone
	default:
	}
	return p.cmd.Process.Signal(sig)
}

// ExitCode maps a finished command's error to an exit status. A command
// that could not run at all reports -1 and the error.
func ExitCode(err error) (sandbox.ExitStatus, error) {
	if err == nil {
		return sandbox.ExitStatus{Code: 0}, nil
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return sandbox.ExitStatus{Code: ee.ExitCode()}, nil
	}
	return sandbox.ExitStatus{Code: -1}, err
}

// Terminate sends SIGTERM to procs, then SIGKILL to those still running
// after grace (or once ctx ends), and waits for all of them.
func Terminate(ctx context.Context, procs []*Process, grace time.Duration) {
	for _, p := range procs {
		_ = p.Signal(syscall.SIGTERM)
	}
	// Closed once grace has passed; unlike a timer channel it stays readable
	// for every process in the loop.
	expired := make(chan struct{})
	t := time.AfterFunc(grace, func() { close(expired) })
	defer t.Stop()
	for _, p := range procs {
		select {
		case <-p.done:
			continue
		case <-expired:
		case <-ctx.Done():
		}
		_ = p.Signal(syscall.SIGKILL)
		<-p.done
	}
}

// Group tracks the running processes of one sandbox.
type Group struct {
	mu    sync.Mutex
	procs map[*Process]struct{}
}

// Start starts cmd as a member of g; it leaves g when it exits.
func (g *Group) Start(cmd *exec.Cmd) (*Process, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	p, err := Start(cmd, g.remove)
	if err != nil {
		return nil, err
	}
	if g.procs == nil {
		g.procs = map[*Process]struct{}{}
	}
	select {
	case <-p.done: // exited before it could be added
	default:
		g.procs[p] = struct{}{}
	}
	return p, nil
}

func (g *Group) remove(p *Process) {
	g.mu.Lock()
	delete(g.procs, p)
	g.mu.Unlock()
}

// Running returns the processes that have not exited yet.
func (g *Group) Running() []*Process {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]*Process, 0, len(g.procs))
	for p := range g.procs {
		out = append(out, p)
	}
	return out
}
