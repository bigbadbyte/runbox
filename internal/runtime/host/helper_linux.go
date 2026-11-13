//go:build linux

package host

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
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
	userns := usernsOf(spec) != nil
	if !userns {
		// Join the holder's network namespace (the child inherits it). With a
		// user namespace the child gets its own instead: the holder's would
		// be owned by the initial user namespace (no NET_ADMIN for the
		// runner, and its sysfs superblock would be unusable).
		ns, err := os.Open(fmt.Sprintf("/proc/%d/ns/net", pid))
		if err != nil {
			return 0, fmt.Errorf("network namespace of the holder: %w", err)
		}
		defer ns.Close()
		if err := unix.Setns(int(ns.Fd()), unix.CLONE_NEWNET); err != nil {
			return 0, fmt.Errorf("join the holder's network namespace: %w", err)
		}
	}
	self, err := os.Executable()
	if err != nil {
		return 0, err
	}
	usernsBase := 0
	if u := usernsOf(spec); u != nil {
		usernsBase = u.UIDBase
	}
	runnerCg, err := leafCgroups(usernsBase)
	if err != nil {
		return 0, err
	}
	defer runnerCg.Close()
	cmd := exec.Command(self, HelperArg, spec)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), envStage+"=2")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWNS | syscall.CLONE_NEWPID | syscall.CLONE_NEWUTS | syscall.CLONE_NEWIPC | syscall.CLONE_NEWCGROUP,
		Pdeathsig:   syscall.SIGKILL,
		UseCgroupFD: true, CgroupFD: int(runnerCg.Fd()), // born in the runner leaf: its cgroup ns root
	}
	syncW, err := usernsSetup(cmd, spec)
	if err != nil {
		return 0, err
	}
	if err := cmd.Start(); err != nil {
		return 0, fmt.Errorf("enter namespaces: %w", err)
	}
	if err := prepareUsernsRunner(syncW, cmd, spec, pid); err != nil {
		return 0, err
	}
	return waitChild(cmd)
}

// usernsPrepare: with a user namespace, the parent (root in the initial
// user namespace) ID-maps the image lower, mounts the overlay root, moves
// the holder's interface into the child's own network namespace, records
// the child's pid for the resource metrics and tells the child to proceed.
func prepareUsernsRunner(syncW *os.File, cmd *exec.Cmd, spec string, holderPid int) error {
	if syncW == nil {
		return nil
	}
	child := cmd.Process.Pid
	if err := parentOverlay(spec, child); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("overlay (userns): %w", err)
	}
	if err := moveInterface(spec, holderPid, child); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := os.WriteFile(netpidFile(spec), []byte(strconv.Itoa(child)+"\n"), 0o644); err != nil {
		return err
	}
	_, _ = syncW.Write([]byte("go"))
	return syncW.Close()
}

// moveInterface moves the holder's interface into the child's network
// namespace (its address is flushed by the move; the child re-adds it from
// the spec's net fields).
func moveInterface(spec string, holderPid, childPid int) error {
	s, err := readSpec(spec)
	if err != nil {
		return err
	}
	if s.Net == nil || s.Net.If == "" {
		return errors.New("sandbox spec: userns without net fields")
	}
	out, err := exec.Command("nsenter", "-t", strconv.Itoa(holderPid), "-n",
		"ip", "link", "set", s.Net.If, "netns", strconv.Itoa(childPid)).CombinedOutput()
	if err != nil {
		return fmt.Errorf("move the holder's %s into the runner's netns: %w: %s", s.Net.If, err, out)
	}
	return nil
}

// netpidFile: the runner's pid file (read back for the network metrics: the
// runner's own netns, not the holder's now-empty one).
func netpidFile(spec string) string {
	s, _ := readSpec(spec)
	return filepath.Join(filepath.Dir(s.Root), "upper", "netpid")
}

// waitChild forwards signals to the child and returns its exit code.
func waitChild(cmd *exec.Cmd) (int, error) {
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	err := cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

// leafCgroups splits the unit's cgroup (delegated to it) into two leaves:
// "supervisor" for this process and "runner" for the runner's namespaces,
// so no process stays in the unit's own cgroup. Only then can the runner's
// dockerd enable controllers below its cgroup namespace root (cgroup v2:
// no processes in a cgroup that delegates controllers). Returns the open
// runner leaf (for CLONE_INTO_CGROUP).
func leafCgroups(base int) (*os.File, error) {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return nil, err
	}
	rel := strings.TrimSpace(strings.TrimPrefix(string(b), "0::"))
	unit := filepath.Join("/sys/fs/cgroup", rel)
	for _, leaf := range []string{"supervisor", "runner"} {
		if err := os.Mkdir(filepath.Join(unit, leaf), 0o755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, fmt.Errorf("cgroup leaf %s: %w", leaf, err)
		}
	}
	if err := os.WriteFile(filepath.Join(unit, "supervisor", "cgroup.procs"), []byte("0"), 0o644); err != nil {
		return nil, fmt.Errorf("move the helper into its cgroup leaf: %w", err)
	}
	if base > 0 {
		// With a user namespace, the runner's root manages its cgroup
		// subtree; the runner leaf must be owned by the range's base uid
		// (host root is unmapped there).
		runner := filepath.Join(unit, "runner")
		for _, f := range []string{"", "cgroup.procs", "cgroup.subtree_control", "cgroup.threads"} {
			if err := os.Chown(filepath.Join(runner, f), base, base); err != nil {
				return nil, fmt.Errorf("chown runner cgroup: %w", err)
			}
		}
	}
	ctl, err := os.ReadFile(filepath.Join(unit, "cgroup.controllers"))
	if err == nil {
		_ = os.WriteFile(filepath.Join(unit, "cgroup.subtree_control"), []byte(controllers(string(ctl))), 0o644)
	}
	return os.Open(filepath.Join(unit, "runner"))
}

// controllers turns "cpu io memory" into "+cpu +io +memory".
func controllers(list string) string {
	f := strings.Fields(list)
	for i := range f {
		f[i] = "+" + f[i]
	}
	return strings.Join(f, " ")
}

// usernsSetup: when the spec has a user namespace, add the mappings to cmd
// and return the sync pipe's write end (the parent writes "go" after the
// overlay is mounted; the child reads it before proceeding).
func usernsSetup(cmd *exec.Cmd, spec string) (*os.File, error) {
	u := usernsOf(spec)
	if u == nil {
		return nil, nil
	}
	cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET
	cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: u.UIDBase, Size: u.UIDSize}}
	cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: u.UIDBase, Size: u.UIDSize}}
	// Credential{0,0} is required: without it the child runs as the unmapped
	// overflow uid 65534 with no capabilities and every mount fails EPERM
	// (the first prototype's bug). setgroups is allowed for apt (drops to _apt).
	cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 0, Gid: 0}
	cmd.SysProcAttr.GidMappingsEnableSetgroups = true
	rd, wr, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{rd} // fd 3 in the child
	return wr, nil
}

// parentOverlay: the parent (host root) ID-maps the image lower to the
// child's user namespace and mounts the overlay root. The child sees the
// mount through the shared mount propagation (the host's root is shared).
func parentOverlay(spec string, pid int) error {
	s, err := readSpec(spec)
	if err != nil {
		return err
	}
	lower, err := os.ReadFile(filepath.Join(filepath.Dir(s.Root), "lower"))
	if err != nil {
		return fmt.Errorf("lower path: %w", err)
	}
	lowerPath := strings.TrimSpace(string(lower))
	dir := filepath.Dir(s.Root)
	// ID-map the lower to the child's user namespace.
	ns, err := os.Open(fmt.Sprintf("/proc/%d/ns/user", pid))
	if err != nil {
		return err
	}
	defer ns.Close()
	tree, err := unix.OpenTree(unix.AT_FDCWD, lowerPath, unix.OPEN_TREE_CLONE|unix.OPEN_TREE_CLOEXEC)
	if err != nil {
		return fmt.Errorf("open_tree %s: %w", lowerPath, err)
	}
	defer unix.Close(tree)
	attr := &unix.MountAttr{Attr_set: unix.MOUNT_ATTR_IDMAP, Userns_fd: uint64(ns.Fd())}
	if err := unix.MountSetattr(tree, "", unix.AT_EMPTY_PATH, attr); err != nil {
		return fmt.Errorf("idmap %s: %w", lowerPath, err)
	}
	idLower := filepath.Join(dir, "idlower")
	if err := os.MkdirAll(idLower, 0o755); err != nil {
		return err
	}
	if err := unix.MoveMount(tree, "", unix.AT_FDCWD, idLower, unix.MOVE_MOUNT_F_EMPTY_PATH); err != nil {
		return fmt.Errorf("move_mount: %w", err)
	}
	// Mount the overlay over the ID-mapped lower; the child sees the mount
	// through the shared mount propagation (the host's root is shared) and
	// the lower's files with the ID-mapping applied (proto2).
	opts := "lowerdir=" + idLower + ",upperdir=" + filepath.Join(dir, "upper") +
		",workdir=" + filepath.Join(dir, "work")
	if err := unix.Mount("overlay", s.Root, "overlay", 0, opts); err != nil {
		return fmt.Errorf("overlay: %w", err)
	}
	return nil
}

// readSpec reads and decodes the sandbox spec.
func readSpec(spec string) (sandbox.Spec, error) {
	var s sandbox.Spec
	b, err := os.ReadFile(spec)
	if err != nil {
		return s, err
	}
	return s, json.Unmarshal(b, &s)
}

// usernsOf reads the spec's user namespace range (nil if none).
func usernsOf(spec string) *sandbox.UsernsSpec {
	b, err := os.ReadFile(spec)
	if err != nil {
		return nil
	}
	var s sandbox.Spec
	if json.Unmarshal(b, &s) != nil || s.Userns == nil || s.Userns.UIDSize <= 0 {
		return nil
	}
	return s.Userns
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
	if s.Userns != nil {
		// Wait for the parent to ID-map the lower, mount the overlay and
		// move the holder's interface into this network namespace.
		buf := make([]byte, 2)
		if _, err := os.NewFile(3, "sync").Read(buf); err != nil || string(buf) != "go" {
			return fmt.Errorf("parent did not finish the setup: %v", err)
		}
		if err := netSetup(s); err != nil {
			return err
		}
		if s.ResolvConf != "" {
			_ = os.WriteFile(filepath.Join(s.Root, "etc", "resolv.conf"), []byte(s.ResolvConf), 0o644)
		}
		if err := os.WriteFile(filepath.Join(s.Root, "etc", "hostname"), []byte(s.Hostname+"\n"), 0o644); err != nil {
			return err
		}
	}
	return sandbox.Enter(s)
}

// netSetup configures the interface the parent moved into this network
// namespace (the holder's): own namespace, so the runner has NET_ADMIN over
// it (its dockerd's iptables work; sysfs gets a superblock owned by this
// user namespace).
func netSetup(s sandbox.Spec) error {
	if s.Net == nil || s.Net.If == "" {
		return errors.New("sandbox spec: userns without net fields")
	}
	cmds := [][]string{
		{"ip", "link", "set", "lo", "up"},
		{"ip", "addr", "add", s.Net.IP + "/" + strconv.Itoa(s.Net.PrefixLen), "dev", s.Net.If},
		{"ip", "link", "set", s.Net.If, "up"},
		{"ip", "route", "add", "default", "via", s.Net.GW},
	}
	for _, c := range cmds {
		if out, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("net setup %v: %w: %s", c, err, out)
		}
	}
	return nil
}
