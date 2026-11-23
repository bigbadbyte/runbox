package runc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// The runtime binary's command line (runc's; runsc and kata-runtime accept
// the same subset).

func (b *Backend) command(ctx context.Context, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, b.cfg.Runtime, args...)
}

// run boots the bundle detached. Detached run is used rather than two-phase
// create+start, which can block in nested environments. Its output goes to
// a file, not a pipe: the container inherits these descriptors, and a pipe
// would keep Run waiting for EOF forever.
func (b *Backend) run(ctx context.Context, stateDir, bundle, id string) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("state dir: %w", err)
	}
	errPath := stateFile(stateDir, "run.err")
	errFile, err := os.Create(errPath)
	if err != nil {
		return fmt.Errorf("run log: %w", err)
	}
	defer errFile.Close()
	cmd := b.command(ctx, "--root", stateDir, "run", "--bundle", bundle, "--detach", "--pid-file", stateFile(stateDir, "pid"), id)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, errFile, errFile
	if err := cmd.Run(); err != nil {
		msg, _ := os.ReadFile(errPath)
		return fmt.Errorf("%s run: %w: %s", b.cfg.Runtime, err, strings.TrimSpace(string(msg)))
	}
	return nil
}

// running reports whether the container's init is alive, per `state`.
func (b *Backend) running(ctx context.Context, stateDir, id string) bool {
	out, err := b.command(ctx, "--root", stateDir, "state", id).Output()
	if err != nil {
		return false
	}
	var st struct {
		Status string `json:"status"`
	}
	return json.Unmarshal(out, &st) == nil && (st.Status == "running" || st.Status == "created")
}

func (b *Backend) kill(ctx context.Context, stateDir, id string, sig syscall.Signal) {
	if out, err := b.command(ctx, "--root", stateDir, "kill", "--all", id, fmt.Sprint(int(sig))).CombinedOutput(); err != nil {
		b.cfg.Logger.Debug("runc: kill", "id", id, "signal", sig, "err", err, "output", strings.TrimSpace(string(out)))
	}
}

func (b *Backend) delete(ctx context.Context, stateDir, id string) {
	if out, err := b.command(ctx, "--root", stateDir, "delete", "--force", id).CombinedOutput(); err != nil {
		b.cfg.Logger.Warn("runc: delete", "id", id, "err", err, "output", strings.TrimSpace(string(out)))
	}
}
