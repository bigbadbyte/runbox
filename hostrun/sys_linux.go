package hostrun

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// HostSys implements Sys with mount(2) and systemd-run/systemctl.
type HostSys struct{}

var _ Sys = HostSys{}

// Seams for what needs root, systemd or a kernel; tests replace them.
var (
	mountFn   = syscall.Mount
	unmountFn = syscall.Unmount
	// runCmd runs a command and returns its combined output.
	runCmd = func(name string, args ...string) ([]byte, error) { return exec.Command(name, args...).CombinedOutput() }
	// procRoot and cgroupRoot are read by mounted and Check.
	procRoot   = "/proc"
	cgroupRoot = "/sys/fs/cgroup"
	lookPath   = exec.LookPath
	// unitPoll is StartUnit's wait between MainPID checks.
	unitPoll = 100 * time.Millisecond
)

// MountOverlay mounts an overlay (lower read-only, upper/work per sandbox).
func (HostSys) MountOverlay(lower, upper, work, target string) error {
	data := "lowerdir=" + lower + ",upperdir=" + upper + ",workdir=" + work
	if err := mountFn("overlay", target, "overlay", 0, data); err != nil {
		return fmt.Errorf("overlay %s: %w", target, err)
	}
	return nil
}

// Unmount detaches target and everything under it (no error if nothing is
// mounted).
func (HostSys) Unmount(target string) error {
	if !mounted(target) {
		return nil
	}
	err := unmountFn(target, syscall.MNT_DETACH)
	if err == nil || errors.Is(err, syscall.EINVAL) || errors.Is(err, syscall.ENOENT) {
		return nil
	}
	return err
}

// mounted reports whether target is a mount point (/proc/self/mountinfo).
func mounted(target string) bool {
	b, err := os.ReadFile(procRoot + "/self/mountinfo")
	if err != nil {
		return true // can't tell: try to unmount
	}
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) > 4 && f[4] == target {
			return true
		}
	}
	return false
}

// devicesAllowed: what a sandbox may open (rootplan.Devices and ptys);
// systemd's device filter denies the rest, also nodes made with mknod.
var devicesAllowed = []string{"/dev/null rwm", "/dev/zero rwm", "/dev/full rwm", "/dev/random rwm", "/dev/urandom rwm",
	"/dev/tty rwm", "/dev/net/tun rwm", "char-pts rwm"}

// EnvNetPid passes the holder's pid to the helper (gha-scaleset's name).
const EnvNetPid = "GHA_HOST_RUNNER_NETPID"

// unitArgs: systemd-run arguments for u (a transient service: it survives
// a restart of the caller; KillMode=control-group stops the whole tree).
func unitArgs(u Unit) []string {
	a := []string{"--unit", u.Name + ".service", "--quiet", "--collect", "--no-block",
		"-p", "Type=exec", "-p", "KillMode=control-group", "-p", "Delegate=yes",
		"-p", "DevicePolicy=closed", "-p", "TasksMax=infinity", "-p", "LimitNOFILE=1048576"}
	for _, d := range devicesAllowed {
		a = append(a, "-p", "DeviceAllow="+d)
	}
	if u.Slice != "" {
		a = append(a, "--slice", u.Slice)
	}
	a = append(a, limitArgs(u.Limits)...)
	// the helper joins the holder's network namespace itself
	a = append(a, "-E", EnvNetPid+"="+strconv.Itoa(u.NetPid), "--")
	return append(a, u.Argv...)
}

func limitArgs(l UnitLimits) []string {
	var a []string
	prop := func(cond bool, kv string) {
		if cond {
			a = append(a, "-p", kv)
		}
	}
	prop(l.MemoryBytes > 0, "MemoryMax="+strconv.FormatInt(l.MemoryBytes, 10))
	prop(l.MemoryBytes > 0, "MemorySwapMax=0")
	prop(l.CPUMillis > 0, "CPUQuota="+strconv.FormatInt(l.CPUMillis/10, 10)+"%")
	prop(l.Pids > 0, "TasksMax="+strconv.FormatInt(l.Pids, 10))
	prop(l.CPUShares > 0, "CPUWeight="+strconv.FormatInt(max(1, min(10000, l.CPUShares*100/1024)), 10))
	prop(l.MemoryLowBytes > 0, "MemoryLow="+strconv.FormatInt(l.MemoryLowBytes, 10))
	prop(l.IOWeight > 0, "IOWeight="+strconv.Itoa(int(l.IOWeight)))
	return a
}

// StartUnit starts u and waits until it has a main process.
func (HostSys) StartUnit(u Unit) error {
	if out, err := runCmd("systemd-run", unitArgs(u)...); err != nil {
		return fmt.Errorf("systemd-run %s: %w: %s", u.Name, err, strings.TrimSpace(string(out)))
	}
	for range 50 {
		out, _ := runCmd("systemctl", "show", "-P", "MainPID", u.Name+".service")
		if pid, _ := strconv.Atoi(strings.TrimSpace(string(out))); pid > 0 {
			return nil
		}
		time.Sleep(unitPoll)
	}
	return fmt.Errorf("unit %s did not start", u.Name)
}

// StopUnit stops the unit (all its processes) and waits for it.
func (HostSys) StopUnit(name string) error {
	out, err := runCmd("systemctl", "stop", name+".service")
	if err != nil && !strings.Contains(string(out), "not loaded") {
		return fmt.Errorf("systemctl stop %s: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	_, _ = runCmd("systemctl", "reset-failed", name+".service")
	return nil
}

// UnitActive reports whether the unit is active, activating or
// deactivating.
func (HostSys) UnitActive(name string) bool {
	out, _ := runCmd("systemctl", "is-active", name+".service")
	s := strings.TrimSpace(string(out))
	return s == "active" || s == "activating" || s == "deactivating"
}

// Check: systemd-run present, overlayfs available, cgroup v2.
func (HostSys) Check() error {
	if _, err := lookPath("systemd-run"); err != nil {
		return errors.New("systemd-run not found (host sandboxes are systemd services)")
	}
	if !hasOverlay() {
		_, _ = runCmd("modprobe", "overlay")
		if !hasOverlay() {
			return errors.New("overlayfs not available")
		}
	}
	if _, err := os.Stat(cgroupRoot + "/cgroup.controllers"); err != nil {
		return errors.New("cgroup v2 needed")
	}
	return nil
}

func hasOverlay() bool {
	b, err := os.ReadFile(procRoot + "/filesystems")
	return err == nil && strings.Contains(string(b), "\toverlay\n")
}
