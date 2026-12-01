package hostrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
)

// EnvStage marks the helper's second stage (inside the new namespaces):
// "2" reads the spec file (root), "2u" (user namespace) reads it from fd 3,
// where the parent writes it once the root is ready (the file is root's
// 0600 and the child's root an unprivileged host uid). gha-scaleset's name.
const EnvStage = "GHA_HOST_RUNNER_STAGE"

// Helper exit codes.
const (
	exitUsage = 64
	exitFail  = 70
)

func lockOSThread() { runtime.LockOSThread() }

// specFD is where a userns stage 2 reads its spec (ExtraFiles[0]); a
// variable for tests.
var specFD uintptr = 3

// Helper is the sandbox helper, the main process of a sandbox's unit; a
// frontend's binary calls it with the args after its helper argv (the
// spec path). Stage 1 joins the holder's network namespace (without a user
// namespace) and re-execs the binary (same argv) in new mount, pid, uts,
// ipc and cgroup namespaces; stage 2 (pid 1 there) builds the root and
// execs the init process. Returns the exit code.
func Helper(args []string) int {
	if len(args) != 1 {
		fmt.Fprintln(os.Stderr, "usage: <helper argv> <spec.json>")
		return exitUsage
	}
	var err error
	code := 0
	if st := os.Getenv(EnvStage); st == "2" || st == "2u" {
		err = stage2(args[0], st == "2u")
	} else {
		code, err = stage1(args[0])
	}
	if err == nil {
		return code
	}
	fmt.Fprintln(os.Stderr, "host sandbox:", err)
	return exitFail
}

func readSpec(raw []byte, from string) (rootplan.Spec, error) {
	var s rootplan.Spec
	if err := json.Unmarshal(raw, &s); err != nil {
		return s, fmt.Errorf("spec %s: %w", from, err)
	}
	return s, nil
}

func stage1(specPath string) (int, error) {
	hk.lockOSThread() // setns applies to this thread; the child inherits it
	pid, err := strconv.Atoi(os.Getenv(EnvNetPid))
	if err != nil || pid <= 0 {
		return 0, errors.New(EnvNetPid + " not set")
	}
	raw, err := os.ReadFile(specPath)
	if err != nil {
		return 0, err
	}
	s, err := readSpec(raw, specPath)
	if err != nil {
		return 0, err
	}
	if s.Userns == nil {
		if err := joinNetns(pid); err != nil {
			return 0, err
		}
	}
	cmd, leaf, err := childCmd(specPath, s)
	if err != nil {
		return 0, err
	}
	defer leaf.Close()
	syncW, err := usernsSetup(cmd, s)
	if err != nil {
		return 0, err
	}
	if err := hk.start(cmd); err != nil {
		return 0, fmt.Errorf("enter namespaces: %w", err)
	}
	if err := prepareUserns(syncW, cmd, s, raw, pid); err != nil {
		return 0, err
	}
	return waitChild(cmd)
}

// joinNetns joins the holder's network namespace.
func joinNetns(pid int) error {
	ns, err := os.Open(fmt.Sprintf("%s/%d/ns/net", procRoot, pid))
	if err != nil {
		return fmt.Errorf("network namespace of the holder: %w", err)
	}
	defer ns.Close()
	if err := hk.setns(int(ns.Fd()), syscall.CLONE_NEWNET); err != nil {
		return fmt.Errorf("join the holder's network namespace: %w", err)
	}
	return nil
}

// childCmd: this binary again (same argv) as stage 2, born in the
// sandbox's cgroup leaf.
func childCmd(specPath string, s rootplan.Spec) (*exec.Cmd, *os.File, error) {
	self, err := hk.executable()
	if err != nil {
		return nil, nil, err
	}
	base, stage := 0, "2"
	if s.Userns != nil {
		base, stage = s.Userns.UIDBase, "2u"
	}
	leaf, err := leafCgroups(base)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(self, append(helperPrefix(hk.args()), specPath)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), EnvStage+"="+stage)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWUTS | syscall.CLONE_NEWIPC | syscall.CLONE_NEWCGROUP,
		Pdeathsig:   syscall.SIGKILL,
		UseCgroupFD: true, CgroupFD: int(leaf.Fd()), // born in the sandbox leaf: its cgroup ns root
	}
	return cmd, leaf, nil
}

// leafCgroups splits the unit's (delegated) cgroup into "supervisor" for
// this process and "runner" for the sandbox, so no process stays in the
// unit's own cgroup: only then can the sandbox's dockerd enable
// controllers below it (cgroup v2). Returns the open sandbox leaf.
func leafCgroups(base int) (*os.File, error) {
	b, err := os.ReadFile(procRoot + "/self/cgroup")
	if err != nil {
		return nil, err
	}
	unit := filepath.Join(cgroupRoot, strings.TrimSpace(strings.TrimPrefix(string(b), "0::")))
	for _, leaf := range []string{"supervisor", "runner"} {
		if err := os.Mkdir(filepath.Join(unit, leaf), 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("cgroup leaf %s: %w", leaf, err)
		}
	}
	if err := os.WriteFile(filepath.Join(unit, "supervisor", "cgroup.procs"), []byte("0"), 0o644); err != nil {
		return nil, fmt.Errorf("move the helper into its cgroup leaf: %w", err)
	}
	if base > 0 { // the sandbox's root (the range's base uid) manages its subtree
		for _, f := range []string{"", "cgroup.procs", "cgroup.subtree_control", "cgroup.threads"} {
			if err := chownFunc(filepath.Join(unit, "runner", f), base, base); err != nil {
				return nil, fmt.Errorf("chown sandbox cgroup: %w", err)
			}
		}
	}
	if ctl, err := os.ReadFile(filepath.Join(unit, "cgroup.controllers")); err == nil {
		_ = os.WriteFile(filepath.Join(unit, "cgroup.subtree_control"), []byte(controllers(string(ctl))), 0o644)
	}
	return os.Open(filepath.Join(unit, "runner"))
}

// helperPrefix: the frontend's helper args between the binary and the
// spec path (stage 2 is started the same way).
func helperPrefix(argv []string) []string {
	if len(argv) < 2 {
		return nil
	}
	return append([]string(nil), argv[1:len(argv)-1]...)
}

// controllers turns "cpu io memory" into "+cpu +io +memory".
func controllers(list string) string {
	f := strings.Fields(list)
	for i := range f {
		f[i] = "+" + f[i]
	}
	return strings.Join(f, " ")
}

// waitChild forwards signals to the child and returns its exit code.
func waitChild(cmd *exec.Cmd) (int, error) {
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	defer signal.Stop(sig)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	err := cmd.Wait()
	close(sig)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	return 0, err
}

// stage2 builds the root and execs the init process. fromPipe (user
// namespace): the spec comes from the parent on fd 3, after it set up the
// root and the network.
func stage2(specPath string, fromPipe bool) error {
	var b []byte
	var err error
	if fromPipe {
		f := os.NewFile(specFD, "spec")
		b, err = io.ReadAll(io.LimitReader(f, 1<<20))
		_ = f.Close()
		if err == nil && len(b) == 0 {
			err = errors.New("parent did not finish the setup")
		}
	} else {
		b, err = os.ReadFile(specPath)
	}
	if err != nil {
		return err
	}
	s, err := readSpec(b, specPath)
	if err != nil {
		return err
	}
	if fromPipe {
		if err := usernsChildSetup(s); err != nil {
			return err
		}
	}
	return hk.enter(b)
}

// enterSpec is rootplan.Enter of a spec as JSON.
func enterSpec(b []byte) error {
	s, err := readSpec(b, "")
	if err != nil {
		return err
	}
	return rootplan.Enter(s)
}
