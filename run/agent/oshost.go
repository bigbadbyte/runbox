package agent

import (
	"context"
	"errors"
	"os"
	osexec "os/exec"
	"syscall"
	"time"
)

// OSHost is the Host of a real box: os and os/exec. A step's process gets
// its own process group, so a timeout or a cancellation kills its children
// too (after WaitDelay, the group gets SIGKILL).
type OSHost struct {
	// TempDir holds scripts and file command files ("": os.TempDir()).
	TempDir string
	// Grace is how long a cancelled step gets after SIGTERM (0: 10s).
	Grace time.Duration
}

// Start implements Host.
func (h OSHost) Start(ctx context.Context, p Proc) (Process, error) {
	cmd := osexec.CommandContext(ctx, p.Args[0], p.Args[1:]...)
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = p.Env, p.Dir, p.Stdout, p.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = h.Grace
	if cmd.WaitDelay == 0 {
		cmd.WaitDelay = 10 * time.Second
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return osProc{cmd: cmd, ctx: ctx}, nil
}

type osProc struct {
	cmd *osexec.Cmd
	ctx context.Context
}

// Wait implements Process: the exit code; a non-exit error, or ctx's
// error when the process was stopped because ctx ended.
func (p osProc) Wait() (int, error) {
	err := p.cmd.Wait()
	_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) // leftovers of the group
	if p.ctx.Err() != nil {
		return -1, p.ctx.Err()
	}
	var ee *osexec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}

// TempFile implements Host.
func (h OSHost) TempFile(pattern string) (string, error) {
	f, err := os.CreateTemp(h.TempDir, pattern)
	if err != nil {
		return "", err
	}
	return f.Name(), f.Close()
}

// ReadFile implements Host.
func (OSHost) ReadFile(path string) ([]byte, error) { return os.ReadFile(path) }

// WriteFile implements Host (mode 0600: scripts may hold secrets).
func (OSHost) WriteFile(path string, data []byte) error { return os.WriteFile(path, data, 0o600) }

// MkdirAll implements Host.
func (OSHost) MkdirAll(path string) error { return os.MkdirAll(path, 0o755) }

// Remove implements Host.
func (OSHost) Remove(path string) error { return os.Remove(path) }
