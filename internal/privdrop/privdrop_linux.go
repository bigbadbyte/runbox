//go:build linux

// Package privdrop runs the daemon as an unprivileged user after its root
// setup phase (rfc GHA-009).
//
// Go can't reliably change the uid of a running multi-threaded process, so the
// root process re-executes itself as the configured user with exactly the
// capabilities the running daemon still needs as *ambient* capabilities
// (inherited across exec, nothing else), then waits for it and forwards
// signals. The child knows it is the dropped child from an env marker.
//
// Capabilities kept (measured on bbb-invoices with cmd/volprobe, 2026-11-06):
//   - CAP_SYS_ADMIN   staging bind mounts, open_tree/mount_setattr/move_mount
//     (per-job volume attach)
//   - CAP_SYS_PTRACE  open /proc/<runner pid>/ns/user for ID-mapped mounts
//   - CAP_DAC_OVERRIDE, CAP_CHOWN  per-job volume dirs owned by runner uid 1001
//
// Without per-job volumes nothing needs a capability: the set is empty.
package privdrop

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"strconv"
	"syscall"

	"golang.org/x/sys/unix"
)

// EnvChild marks the re-executed, unprivileged child.
const EnvChild = "GHA_SCALESET_DROPPED"

// Caps the daemon keeps when it manages per-job volumes.
var VolumeCaps = []uintptr{unix.CAP_SYS_ADMIN, unix.CAP_SYS_PTRACE, unix.CAP_DAC_OVERRIDE, unix.CAP_CHOWN}

// Test seams. These exist only so tests can observe what Exec and lockDown
// would do without being root; production code never reassigns them and they
// default to the real calls.
var (
	// geteuid is os.Geteuid (tests: pretend to be root).
	geteuid = os.Geteuid
	// executable is os.Executable (tests: simulate a lookup failure).
	executable = os.Executable
	// allThreadsSyscall is syscall.AllThreadsSyscall (tests: record the
	// prctl calls instead of locking down the test process).
	allThreadsSyscall = syscall.AllThreadsSyscall
	// startChild is (*exec.Cmd).Start (tests: inspect the command instead
	// of starting it with dropped credentials).
	startChild = (*exec.Cmd).Start
)

// IsChild reports whether this process is the dropped child.
func IsChild() bool { return os.Getenv(EnvChild) == "1" }

// Target resolves a user name (or uid) to uid, primary gid and supplementary
// groups (incl. the docker group if the user is in it).
func Target(name string) (uid, gid uint32, groups []uint32, err error) {
	u, err := user.Lookup(name)
	if err != nil {
		if _, e2 := strconv.Atoi(name); e2 == nil {
			u, err = user.LookupId(name)
		}
		if err != nil {
			return 0, 0, nil, fmt.Errorf("user %q: %w", name, err)
		}
	}
	u64, _ := strconv.ParseUint(u.Uid, 10, 32)
	g64, _ := strconv.ParseUint(u.Gid, 10, 32)
	gids, _ := u.GroupIds()
	for _, g := range gids {
		if n, err := strconv.ParseUint(g, 10, 32); err == nil {
			groups = append(groups, uint32(n))
		}
	}
	return uint32(u64), uint32(g64), groups, nil
}

// Exec re-runs the current binary with the same arguments as the given user,
// keeping only caps (ambient). It blocks until the child exits, forwarding
// SIGTERM/SIGINT/SIGHUP, and returns the child's exit code.
func Exec(name string, caps []uintptr, extraEnv ...string) (int, error) {
	if geteuid() != 0 {
		return 0, errors.New("privilege drop needs to start as root")
	}
	uid, gid, groups, err := Target(name)
	if err != nil {
		return 0, err
	}
	if uid == 0 {
		return 0, errors.New("user: refusing to \"drop\" to root")
	}
	self, err := executable()
	if err != nil {
		return 0, err
	}
	cmd := exec.Command(self, os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(append(os.Environ(), EnvChild+"=1"), extraEnv...)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential:  &syscall.Credential{Uid: uid, Gid: gid, Groups: groups},
		AmbientCaps: caps,
		Setpgid:     false,
	}
	// Harden what the child inherits: drop every capability it does not
	// keep from the bounding set, and set no_new_privs (setuid/file caps can
	// never give privileges back). Both on all threads of this (root)
	// parent, which from now on only waits for the child.
	if err := lockDown(caps); err != nil {
		return 0, err
	}
	if err := startChild(cmd); err != nil {
		return 0, fmt.Errorf("start as %s: %w", name, err)
	}
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for s := range sig {
			_ = cmd.Process.Signal(s)
		}
	}()
	err = cmd.Wait()
	signal.Stop(sig)
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

func lockDown(keep []uintptr) error {
	kept := map[uintptr]bool{}
	for _, c := range keep {
		kept[c] = true
	}
	for c := uintptr(0); c <= unix.CAP_LAST_CAP; c++ {
		if kept[c] {
			continue
		}
		if _, _, e := allThreadsSyscall(syscall.SYS_PRCTL, unix.PR_CAPBSET_DROP, c, 0); e != 0 && e != syscall.EINVAL {
			return fmt.Errorf("drop capability %d from the bounding set: %w", c, e)
		}
	}
	if _, _, e := allThreadsSyscall(syscall.SYS_PRCTL, unix.PR_SET_NO_NEW_PRIVS, 1, 0); e != 0 {
		return fmt.Errorf("set no_new_privs: %w", e)
	}
	return nil
}

// Bounding returns the bounding set of this process (tests, logs).
func Bounding() (uint64, error) {
	var m uint64
	for c := uintptr(0); c <= unix.CAP_LAST_CAP; c++ {
		r, err := unix.PrctlRetInt(unix.PR_CAPBSET_READ, c, 0, 0, 0)
		if err != nil {
			return 0, err
		}
		if r == 1 {
			m |= 1 << c
		}
	}
	return m, nil
}

// Current returns the effective capabilities of this process (for logs and tests).
func Current() (effective uint64, err error) {
	hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
	var data [2]unix.CapUserData
	if err := unix.Capget(&hdr, &data[0]); err != nil {
		return 0, err
	}
	return uint64(data[0].Effective) | uint64(data[1].Effective)<<32, nil
}

// Names renders a capability mask.
func Names(mask uint64) []string {
	names := map[uintptr]string{unix.CAP_SYS_ADMIN: "sys_admin", unix.CAP_SYS_PTRACE: "sys_ptrace",
		unix.CAP_DAC_OVERRIDE: "dac_override", unix.CAP_CHOWN: "chown", unix.CAP_FOWNER: "fowner",
		unix.CAP_NET_ADMIN: "net_admin", unix.CAP_SETUID: "setuid", unix.CAP_SETGID: "setgid"}
	var out []string
	for c := uintptr(0); c < 64; c++ {
		if mask&(1<<c) != 0 {
			if n, ok := names[c]; ok {
				out = append(out, n)
			} else {
				out = append(out, "cap"+strconv.Itoa(int(c)))
			}
		}
	}
	return out
}
