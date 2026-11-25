package docker

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/pkg/stdcopy"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Exec implements engine.Execer. Attaching starts the process; stdout and
// stderr arrive multiplexed on one stream and are split again.
func (d *Docker) Exec(ctx context.Context, id string, p engine.ExecSpec) (sandbox.Process, error) {
	created, err := d.c.ContainerExecCreate(ctx, id, container.ExecOptions{
		Cmd: p.Args, Env: p.Env, AttachStdin: p.Stdin != nil, AttachStdout: true, AttachStderr: true,
	})
	if err != nil {
		return nil, fmt.Errorf("exec in %s: %w", id, notFound(err))
	}
	hj, err := d.c.ContainerExecAttach(ctx, created.ID, container.ExecAttachOptions{})
	if err != nil {
		return nil, fmt.Errorf("exec in %s: attach: %w", id, err)
	}
	pr := &process{d: d, execID: created.ID, done: make(chan struct{})}
	if p.Stdin != nil {
		go func() {
			_, _ = io.Copy(hj.Conn, p.Stdin)
			_ = hj.CloseWrite()
		}()
	}
	stop := context.AfterFunc(ctx, hj.Close) // a cancelled ctx ends the stream
	go func() {
		defer close(pr.done)
		defer stop()
		defer hj.Close()
		_, pr.copyErr = stdcopy.StdCopy(p.Stdout, p.Stderr, hj.Reader)
	}()
	return pr, nil
}

// process is one exec'd process. The Docker API cannot signal it.
type process struct {
	d       *Docker
	execID  string
	done    chan struct{}
	copyErr error
}

// Wait implements sandbox.Process: the output is flushed, then the exit
// code is read from the daemon (-1 if the process is still running, i.e.
// the stream was cut).
func (p *process) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	select {
	case <-p.done:
	case <-ctx.Done():
		return sandbox.ExitStatus{}, ctx.Err()
	}
	insp, err := p.d.c.ContainerExecInspect(context.WithoutCancel(ctx), p.execID)
	if err != nil {
		return sandbox.ExitStatus{Code: -1}, fmt.Errorf("exec %s: %w", p.execID, err)
	}
	if insp.Running {
		return sandbox.ExitStatus{Code: -1}, fmt.Errorf("exec %s: output stream ended early: %v", p.execID, p.copyErr)
	}
	return sandbox.ExitStatus{Code: insp.ExitCode}, nil
}

// Signal implements sandbox.Process: unsupported (the Engine API has no
// call for it); os.ErrProcessDone once the process has finished.
func (p *process) Signal(os.Signal) error {
	select {
	case <-p.done:
		return os.ErrProcessDone
	default:
	}
	return fmt.Errorf("%w: signalling an exec'd process (Docker API)", sandbox.ErrUnsupported)
}
