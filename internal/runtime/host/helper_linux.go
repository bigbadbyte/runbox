//go:build linux

package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	goruntime "runtime"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime/host/sandbox"
)

// envStage marks the helper's second stage (inside the new namespaces).
const envStage = "GHA_HOST_RUNNER_STAGE"

// Helper is the sandbox helper (argv: <self> host-runner-sandbox <spec>),
// the main process of a host runner's systemd unit. Stage 1 joins the
// holder's network namespace and re-execs itself in new mount, pid, uts,
// ipc and cgroup namespaces (a new pid namespace applies to children only);
// stage 2 (pid 1 there) builds the root and execs the entrypoint. Returns
// the exit code.
func Helper(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: gha-scaleset host-runner-sandbox <spec.json>")
		return 64
	}
	var err error
	if os.Getenv(envStage) == "2" {
		err = stage2(args[0])
	} else {
		var code int
		code, err = stage1(args[0])
		if err == nil {
			return code
		}
	}
	fmt.Fprintln(os.Stderr, "host runner sandbox:", err)
	return 70
}

func stage1(spec string) (int, error) {
	goruntime.LockOSThread() // setns applies to this thread; the child inherits it
	pid, err := strconv.Atoi(os.Getenv(EnvNetPid))
	if err != nil || pid <= 0 {
		return 0, errors.New(EnvNetPid + " not set")
	}
	ns, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", pid))
	if err != nil {
		return 0, fmt.Errorf("network namespace of the holder: %w", err)
	}
	defer ns.Close()
	if err := unix.Setns(int(ns.Fd()), unix.CLONE_NEWNET); err != nil {
		return 0, fmt.Errorf("join the holder's network namespace: %w", err)
	}
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(self, HelperArg, spec)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), envStage+"=2")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags: syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWUTS | syscall.CLONE_NEWIPC | syscall.CLONE_NEWCGROUP,
		Pdeathsig:  syscall.SIGKILL,
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("enter namespaces: %w", err)
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	err = cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

func stage2(spec string) error {
	b, err := os.ReadFile(spec)
	if err != nil {
		return err
	}
	var s sandbox.Spec
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("spec %s: %w", spec, err)
	}
	return sandbox.Enter(s)
}
