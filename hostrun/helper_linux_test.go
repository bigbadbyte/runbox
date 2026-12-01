package hostrun

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
)

// helperRig fakes the helper's kernel side; the "child" is /bin/sh
// exiting with code.
type helperRig struct {
	dir     string // a sandbox dir: merged/, lower, ...
	cmds    *cmdLog
	setns   []int
	idmaps  []string
	mounts  []string
	entered []byte
	started *exec.Cmd
}

func newHelperRig(t *testing.T, code int) *helperRig {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	c := &cmdLog{}
	withSysSeams(t, c)
	old, oldChown := hk, chownFunc
	t.Cleanup(func() { hk, chownFunc = old, oldChown })
	chownFunc = func(string, int, int) error { return nil } // the rig's cgroup files are fake
	h := &helperRig{dir: t.TempDir(), cmds: c}
	_ = os.WriteFile(filepath.Join(procRoot, "self/cgroup"), []byte("0::/system.slice/u.service\n"), 0o644)
	unit := filepath.Join(cgroupRoot, "system.slice/u.service")
	_ = os.MkdirAll(unit, 0o755)
	_ = os.WriteFile(filepath.Join(unit, "cgroup.controllers"), []byte("cpu memory\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(h.dir, "merged", "etc"), 0o755)
	_ = os.WriteFile(filepath.Join(h.dir, "lower"), []byte("/img/lower\n"), 0o600)
	hk.setns = func(fd, _ int) error { h.setns = append(h.setns, fd); return nil }
	hk.idmapLower = func(lower string, _ int, target string) error {
		h.idmaps = append(h.idmaps, lower+">"+target)
		return nil
	}
	hk.mount = func(_, target, _ string, _ uintptr, data string) error {
		h.mounts = append(h.mounts, target+" "+data)
		return nil
	}
	hk.run = c.run
	hk.executable = func() (string, error) { return "/self", nil }
	hk.args = func() []string { return []string{"/self", "host-runner-sandbox", "spec"} }
	hk.lockOSThread = func() {}
	hk.enter = func(b []byte) error { h.entered = b; return nil }
	hk.start = func(cmd *exec.Cmd) error {
		h.started = cmd
		real := exec.Command("/bin/sh", "-c", "cat <&3 >/dev/null 2>&1; exit "+strconv.Itoa(code))
		real.ExtraFiles = cmd.ExtraFiles
		if err := real.Start(); err != nil {
			return err
		}
		cmd.Process = real.Process
		_ = os.MkdirAll(filepath.Join(procRoot, strconv.Itoa(real.Process.Pid), "ns"), 0o755)
		_ = os.WriteFile(filepath.Join(procRoot, strconv.Itoa(real.Process.Pid), "ns", "user"), nil, 0o644)
		h.started = real
		return nil
	}
	_ = os.MkdirAll(filepath.Join(procRoot, "77", "ns"), 0o755)
	_ = os.WriteFile(filepath.Join(procRoot, "77", "ns", "net"), nil, 0o644)
	t.Setenv(EnvNetPid, "77")
	t.Setenv(EnvStage, "")
	return h
}

func (h *helperRig) spec(t *testing.T, s rootplan.Spec) string {
	t.Helper()
	s.Root = filepath.Join(h.dir, "merged")
	if s.Argv == nil {
		s.Argv = []string{"/init"}
	}
	b, _ := json.Marshal(s)
	p := filepath.Join(h.dir, "sandbox.json")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHelperStage1(t *testing.T) {
	h := newHelperRig(t, 3)
	p := h.spec(t, rootplan.Spec{Hostname: "r"})
	if code := Helper([]string{p}); code != 3 {
		t.Fatal(code)
	}
	if len(h.setns) != 1 {
		t.Fatal("netns not joined")
	}
	unit := filepath.Join(cgroupRoot, "system.slice/u.service")
	if b, _ := os.ReadFile(filepath.Join(unit, "cgroup.subtree_control")); string(b) != "+cpu +memory" {
		t.Fatalf("%q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(unit, "supervisor/cgroup.procs")); string(b) != "0" {
		t.Fatalf("%q", b)
	}
}

func TestHelperStage1Userns(t *testing.T) {
	h := newHelperRig(t, 0)
	p := h.spec(t, rootplan.Spec{Hostname: "r", Userns: &rootplan.UsernsSpec{UIDBase: 0x70000000, UIDSize: 65536},
		Net: &rootplan.NetSpec{If: "eth0", IP: "10.0.0.2", PrefixLen: 24, GW: "10.0.0.1"}})
	if code := Helper([]string{p}); code != 0 {
		t.Fatal(code)
	}
	if len(h.setns) != 0 {
		t.Fatal("joined the holder's netns with userns")
	}
	if len(h.idmaps) != 1 || h.idmaps[0] != "/img/lower>"+filepath.Join(h.dir, "idlower") {
		t.Fatal(h.idmaps)
	}
	if len(h.mounts) != 1 || !strings.Contains(h.mounts[0], "lowerdir="+filepath.Join(h.dir, "idlower")) {
		t.Fatal(h.mounts)
	}
	pid := strconv.Itoa(h.started.Process.Pid)
	if b, _ := os.ReadFile(filepath.Join(h.dir, "netpid")); string(b) != pid+"\n" {
		t.Fatalf("%q", b)
	}
	if !strings.Contains(strings.Join(h.cmds.calls, "\n"), "nsenter -t 77 -n ip link set eth0 netns "+pid) {
		t.Fatal(h.cmds.calls)
	}
}

func TestHelperStage1Errors(t *testing.T) {
	h := newHelperRig(t, 0)
	p := h.spec(t, rootplan.Spec{})
	if Helper(nil) != exitUsage {
		t.Fatal("usage")
	}
	for name, setup := range map[string]func(){
		"no netpid": func() { t.Setenv(EnvNetPid, "") },
		"no spec":   func() { p = filepath.Join(h.dir, "none") },
		"bad spec":  func() { _ = os.WriteFile(p, []byte("{"), 0o600) },
		"setns":     func() { hk.setns = func(int, int) error { return errBoom } },
		"no holder": func() { t.Setenv(EnvNetPid, "78") },
		"self":      func() { hk.executable = func() (string, error) { return "", errBoom } },
		"start":     func() { hk.start = func(*exec.Cmd) error { return errBoom } },
		"cgroup":    func() { _ = os.Remove(filepath.Join(procRoot, "self/cgroup")) },
		"leaf": func() {
			_ = os.WriteFile(filepath.Join(cgroupRoot, "system.slice/u.service/supervisor"), nil, 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			h = newHelperRig(t, 0)
			p = h.spec(t, rootplan.Spec{})
			setup()
			if code := Helper([]string{p}); code != exitFail {
				t.Fatal(code)
			}
		})
	}
}

func TestHelperUsernsErrors(t *testing.T) {
	us := rootplan.Spec{Userns: &rootplan.UsernsSpec{UIDBase: 0x70000000, UIDSize: 65536},
		Net: &rootplan.NetSpec{If: "eth0", IP: "10.0.0.2", PrefixLen: 24, GW: "10.0.0.1"}}
	for name, setup := range map[string]func(h *helperRig){
		"idmap": func(*helperRig) { hk.idmapLower = func(string, int, string) error { return errBoom } },
		"mount": func(*helperRig) { hk.mount = func(string, string, string, uintptr, string) error { return errBoom } },
		"lower": func(h *helperRig) { _ = os.Remove(filepath.Join(h.dir, "lower")) },
		"move": func(h *helperRig) {
			h.cmds.answers, h.cmds.fail = map[string]string{"nsenter": "x"}, map[string]bool{"nsenter": true}
		},
		"netpid": func(h *helperRig) { _ = os.Mkdir(filepath.Join(h.dir, "netpid"), 0o700) },
		"nsfile": func(*helperRig) {
			hk.start = func(cmd *exec.Cmd) error {
				c := exec.Command("/bin/sh", "-c", "exit 0")
				err := c.Start()
				cmd.Process = c.Process
				return err
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHelperRig(t, 0)
			p := h.spec(t, us)
			setup(h)
			if code := Helper([]string{p}); code != exitFail {
				t.Fatal(code)
			}
		})
	}
	if err := moveInterface(rootplan.Spec{}, 1, 2); err == nil {
		t.Fatal("no net")
	}
	if err := netSetup(rootplan.Spec{}); err == nil {
		t.Fatal("no net")
	}
}

func TestHelperStage2(t *testing.T) {
	h := newHelperRig(t, 0)
	p := h.spec(t, rootplan.Spec{Hostname: "r"})
	t.Setenv(EnvStage, "2")
	if code := Helper([]string{p}); code != 0 || len(h.entered) == 0 {
		t.Fatal(code)
	}
	hk.enter = func([]byte) error { return errBoom }
	if code := Helper([]string{p}); code != exitFail {
		t.Fatal(code)
	}
	if code := Helper([]string{filepath.Join(h.dir, "none")}); code != exitFail {
		t.Fatal(code)
	}
	_ = os.WriteFile(p, []byte("{"), 0o600)
	if code := Helper([]string{p}); code != exitFail {
		t.Fatal(code)
	}
}

func TestHelperStage2Userns(t *testing.T) {
	h := newHelperRig(t, 0)
	s := rootplan.Spec{Root: filepath.Join(h.dir, "merged"), Hostname: "r", Argv: []string{"/i"}, ResolvConf: "nameserver 1.1.1.1\n",
		Net: &rootplan.NetSpec{If: "eth0", IP: "10.0.0.2", PrefixLen: 24, GW: "10.0.0.1"}}
	b, _ := json.Marshal(s)
	t.Setenv(EnvStage, "2u")
	feed := func(data []byte) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(data)
		_ = w.Close()
		fd, err := syscall.Dup(int(r.Fd())) // stage2 closes its own copy
		_ = r.Close()
		if err != nil {
			t.Fatal(err)
		}
		old := specFD
		t.Cleanup(func() { specFD = old })
		specFD = uintptr(fd)
	}
	feed(b)
	if code := Helper([]string{"ignored"}); code != 0 {
		t.Fatal(code)
	}
	if got, _ := os.ReadFile(filepath.Join(s.Root, "etc/hostname")); string(got) != "r\n" {
		t.Fatalf("%q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(s.Root, "etc/resolv.conf")); string(got) != s.ResolvConf {
		t.Fatalf("%q", got)
	}
	if !strings.Contains(strings.Join(h.cmds.calls, "\n"), "ip route add default via 10.0.0.1") {
		t.Fatal(h.cmds.calls)
	}
	feed(nil)
	if code := Helper([]string{"x"}); code != exitFail {
		t.Fatal("empty spec accepted")
	}
	h.cmds.answers, h.cmds.fail = map[string]string{"ip": "no"}, map[string]bool{"ip": true}
	feed(b)
	if code := Helper([]string{"x"}); code != exitFail {
		t.Fatal("net failure ignored")
	}
}

func TestHelperBits(t *testing.T) {
	if helperPrefix([]string{"/self"}) != nil || strings.Join(helperPrefix([]string{"/s", "a", "b", "spec"}), " ") != "a b" {
		t.Fatal("prefix")
	}
	if controllers("cpu io\n") != "+cpu +io" {
		t.Fatal("controllers")
	}
	if err := enterSpec([]byte("{")); err == nil {
		t.Fatal("bad spec entered")
	}
	if sysSetns > 0 {
		if err := setns(-1, syscall.CLONE_NEWNET); err == nil {
			t.Fatal("setns on a bad fd")
		}
	}
	if err := idmapLower("/nonexistent-hostrun", -1, "/x"); err == nil {
		t.Fatal("idmap of a missing path")
	}
	if err := idmapLower("a\x00b", -1, "/x"); err == nil {
		t.Fatal("NUL path")
	}
	cmd := exec.Command("/bin/true")
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	w, err := usernsSetup(cmd, rootplan.Spec{Userns: &rootplan.UsernsSpec{UIDBase: 5, UIDSize: 1}})
	if err != nil || w == nil || cmd.SysProcAttr.UidMappings[0].HostID != 5 || len(cmd.ExtraFiles) != 1 {
		t.Fatal(err)
	}
	_ = w.Close()
	_ = cmd.ExtraFiles[0].Close()
	if !errors.Is(errBoom, errBoom) {
		t.Fatal()
	}
}
