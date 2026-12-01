package hostrun

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// cmdLog fakes runCmd: answers by command line prefix, records calls.
type cmdLog struct {
	calls   []string
	answers map[string]string
	fail    map[string]bool
}

func (c *cmdLog) run(name string, args ...string) ([]byte, error) {
	line := strings.Join(append([]string{name}, args...), " ")
	c.calls = append(c.calls, line)
	for p, ans := range c.answers {
		if strings.HasPrefix(line, p) {
			if c.fail[p] {
				return []byte(ans), errBoom
			}
			return []byte(ans), nil
		}
	}
	return nil, nil
}

func withSysSeams(t *testing.T, c *cmdLog) {
	t.Helper()
	oRun, oMount, oUnmount, oProc, oCg, oLook, oPoll := runCmd, mountFn, unmountFn, procRoot, cgroupRoot, lookPath, unitPoll
	t.Cleanup(func() {
		runCmd, mountFn, unmountFn, procRoot, cgroupRoot, lookPath, unitPoll = oRun, oMount, oUnmount, oProc, oCg, oLook, oPoll
	})
	runCmd, unitPoll = c.run, time.Microsecond
	procRoot, cgroupRoot = t.TempDir(), t.TempDir()
	_ = os.MkdirAll(filepath.Join(procRoot, "self"), 0o755)
}

func TestUnitArgs(t *testing.T) {
	a := unitArgs(Unit{Name: "u", Slice: "s.slice", NetPid: 9, Argv: []string{"/h", "spec"},
		Limits: UnitLimits{CPUMillis: 1500, MemoryBytes: 100, Pids: 7, CPUShares: 2048, MemoryLowBytes: 50, IOWeight: 300}})
	line := strings.Join(a, " ")
	for _, want := range []string{"--unit u.service", "--slice s.slice", "MemoryMax=100", "MemorySwapMax=0", "CPUQuota=150%",
		"TasksMax=7", "CPUWeight=200", "MemoryLow=50", "IOWeight=300", "DevicePolicy=closed", "DeviceAllow=char-pts rwm",
		"-E " + EnvNetPid + "=9 -- /h spec"} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in %s", want, line)
		}
	}
	if a := limitArgs(UnitLimits{}); len(a) != 0 {
		t.Fatal(a)
	}
	if a := limitArgs(UnitLimits{CPUShares: 1}); !slices.Contains(a, "CPUWeight=1") {
		t.Fatal(a)
	}
}

func TestHostSysUnits(t *testing.T) {
	c := &cmdLog{answers: map[string]string{"systemctl show": "123\n", "systemctl is-active u": "active\n",
		"systemctl is-active v": "inactive\n"}}
	withSysSeams(t, c)
	var s HostSys
	if err := s.StartUnit(Unit{Name: "u", Argv: []string{"/h"}}); err != nil {
		t.Fatal(err)
	}
	if !s.UnitActive("u") || s.UnitActive("v") {
		t.Fatal("active")
	}
	if err := s.StopUnit("u"); err != nil {
		t.Fatal(err)
	}
	c.answers = map[string]string{"systemd-run": "nope", "systemctl stop x": "Unit x.service not loaded.", "systemctl stop y": "denied"}
	c.fail = map[string]bool{"systemd-run": true, "systemctl stop x": true, "systemctl stop y": true}
	if err := s.StartUnit(Unit{Name: "u"}); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	if err := s.StopUnit("x"); err != nil {
		t.Fatal(err)
	}
	if err := s.StopUnit("y"); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	c.answers, c.fail = map[string]string{"systemctl show": "0\n"}, nil
	if err := s.StartUnit(Unit{Name: "u"}); err == nil || !strings.Contains(err.Error(), "did not start") {
		t.Fatal(err)
	}
}

func TestHostSysMounts(t *testing.T) {
	withSysSeams(t, &cmdLog{})
	var s HostSys
	var got []string
	mountFn = func(src, target, fstype string, _ uintptr, data string) error {
		got = append(got, fstype+" "+target+" "+data)
		return nil
	}
	if err := s.MountOverlay("/l", "/u", "/w", "/m"); err != nil || got[0] != "overlay /m lowerdir=/l,upperdir=/u,workdir=/w" {
		t.Fatal(err, got)
	}
	mountFn = func(string, string, string, uintptr, string) error { return errBoom }
	if err := s.MountOverlay("/l", "/u", "/w", "/m"); !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	// no mountinfo: try anyway
	unmounted := 0
	unmountFn = func(string, int) error { unmounted++; return syscall.EINVAL }
	if err := s.Unmount("/m"); err != nil || unmounted != 1 {
		t.Fatal(err, unmounted)
	}
	mi := "36 35 0:30 / /m rw - overlay overlay rw\n"
	_ = os.WriteFile(filepath.Join(procRoot, "self/mountinfo"), []byte(mi), 0o644)
	if err := s.Unmount("/other"); err != nil || unmounted != 1 {
		t.Fatal("unmounted a non-mount", err)
	}
	unmountFn = func(string, int) error { return syscall.EBUSY }
	if err := s.Unmount("/m"); !errors.Is(err, syscall.EBUSY) {
		t.Fatal(err)
	}
}

func TestHostSysCheck(t *testing.T) {
	c := &cmdLog{}
	withSysSeams(t, c)
	var s HostSys
	lookPath = func(string) (string, error) { return "", errBoom }
	if err := s.Check(); err == nil || !strings.Contains(err.Error(), "systemd-run") {
		t.Fatal(err)
	}
	lookPath = func(string) (string, error) { return "/bin/systemd-run", nil }
	if err := s.Check(); err == nil || !strings.Contains(err.Error(), "overlay") || !slices.Contains(c.calls, "modprobe overlay") {
		t.Fatal(err, c.calls)
	}
	_ = os.WriteFile(filepath.Join(procRoot, "filesystems"), []byte("nodev\tproc\nnodev\toverlay\n"), 0o644)
	if err := s.Check(); err == nil || !strings.Contains(err.Error(), "cgroup v2") {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(cgroupRoot, "cgroup.controllers"), []byte("cpu"), 0o644)
	if err := s.Check(); err != nil {
		t.Fatal(err)
	}
}
