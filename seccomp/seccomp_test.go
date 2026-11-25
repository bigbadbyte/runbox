package seccomp

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func allowed(l *Linux) map[string]bool {
	m := map[string]bool{}
	for _, s := range l.Syscalls {
		if s.Action == ActAllow && len(s.Args) == 0 {
			for _, n := range s.Names {
				m[n] = true
			}
		}
	}
	return m
}

func TestDefaultBlocksEscapeCalls(t *testing.T) {
	p := Default()
	if p.DefaultAction != ActErrno || !p.Restrictive() {
		t.Fatalf("default action %s", p.DefaultAction)
	}
	l, err := Resolve(p, Env{Arch: "amd64", Kernel: Kernel{6, 8}})
	if err != nil {
		t.Fatal(err)
	}
	checkAllowed(t, allowed(l), map[bool][]string{
		false: {"unshare", "setns", "mount", "keyctl", "add_key", "bpf", "kexec_load", "init_module", "s390_runtime_instr", "riscv_hwprobe"},
		true:  {"read", "write", "execve", "arch_prctl", "ptrace"},
	})
	if !slices.Equal(l.Architectures, []string{"SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32"}) {
		t.Errorf("architectures %v", l.Architectures)
	}
	if _, err := json.Marshal(l); err != nil {
		t.Fatal(err)
	}
}

func checkAllowed(t *testing.T, a map[string]bool, want map[bool][]string) {
	t.Helper()
	for ok, names := range want {
		for _, n := range names {
			if a[n] != ok {
				t.Errorf("%s allowed=%v, want %v", n, a[n], ok)
			}
		}
	}
}

func TestCapsAndKernelConditions(t *testing.T) {
	p := Default()
	l, _ := Resolve(p, Env{Arch: "amd64", Caps: []string{"CAP_SYS_ADMIN"}, Kernel: Kernel{6, 8}})
	if !allowed(l)["unshare"] {
		t.Error("CAP_SYS_ADMIN should allow unshare")
	}
	for _, s := range l.Syscalls {
		if slices.Equal(s.Names, []string{"clone3"}) && s.Action == ActErrno {
			t.Error("clone3 ENOSYS rule excluded by CAP_SYS_ADMIN, still present")
		}
	}
	l, _ = Resolve(p, Env{Arch: "amd64"})
	if allowed(l)["ptrace"] {
		t.Error("unknown kernel: the minKernel rule must be dropped")
	}
	l, _ = Resolve(p, Env{Arch: "amd64", Kernel: Kernel{4, 7}})
	if allowed(l)["ptrace"] {
		t.Error("kernel 4.7 < 4.8")
	}
	l, _ = Resolve(p, Env{Arch: "386", Kernel: Kernel{5, 0}})
	if !allowed(l)["modify_ldt"] || allowed(l)["arch_prctl"] {
		t.Error("x86 arch conditions")
	}
	l, _ = Resolve(p, Env{Arch: "s390x", Kernel: Kernel{5, 0}})
	if !allowed(l)["s390_runtime_instr"] {
		t.Error("s390x include")
	}
}

func TestExcludeMinKernelAndBadVersion(t *testing.T) {
	p := Profile{DefaultAction: ActErrno, Syscalls: []Rule{{Names: []string{"old"}, Action: ActAllow, Excludes: Filter{MinKernel: "5.0"}}}}
	if l, _ := Resolve(p, Env{Kernel: Kernel{4, 19}}); len(l.Syscalls) != 1 {
		t.Error("exclude minKernel: older kernel keeps the rule")
	}
	if l, _ := Resolve(p, Env{Kernel: Kernel{5, 1}}); len(l.Syscalls) != 0 {
		t.Error("exclude minKernel: newer kernel drops the rule")
	}
	p.Syscalls[0].Excludes.MinKernel = "five"
	if _, err := Resolve(p, Env{Kernel: Kernel{5, 1}}); err == nil {
		t.Error("bad minKernel accepted")
	}
}

func TestParse(t *testing.T) {
	for _, bad := range []string{`{`, `{"syscalls":[]}`, `{"defaultAction":"SCMP_ACT_ERRNO","syscalls":[{"names":["x"]}]}`} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	p, err := Parse([]byte(`{"defaultAction":"SCMP_ACT_ALLOW","architectures":["SCMP_ARCH_X86_64"],"syscalls":[{"names":["x"],"action":"SCMP_ACT_ALLOW"}]}`))
	if err != nil || p.Restrictive() {
		t.Fatalf("%+v %v", p, err)
	}
	l, _ := Resolve(p, Env{Arch: "amd64"})
	if !slices.Equal(l.Architectures, []string{"SCMP_ARCH_X86_64"}) {
		t.Errorf("plain OCI architectures %v", l.Architectures)
	}
	p.Syscalls = append(p.Syscalls, Rule{Names: []string{"y"}, Action: ActErrno})
	if !p.Restrictive() {
		t.Error("an errno rule is restrictive")
	}
}

func TestDefaultPanicsOnBrokenEmbed(t *testing.T) {
	old := DefaultJSON
	t.Cleanup(func() { DefaultJSON = old })
	DefaultJSON = []byte(`{}`)
	defer func() {
		if recover() == nil {
			t.Error("no panic")
		}
	}()
	Default()
}

func TestKernel(t *testing.T) {
	for in, want := range map[string]Kernel{"6.8.0-147-generic": {6, 8}, "4.8": {4, 8}, "5.15+": {5, 15}} {
		if k, err := ParseKernel(in); err != nil || k != want {
			t.Errorf("%s: %v %v", in, k, err)
		}
	}
	for _, bad := range []string{"6", "a.b", "6.x"} {
		if _, err := ParseKernel(bad); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	if k := HostEnv(nil).Kernel; k == (Kernel{}) {
		t.Error("host kernel unknown")
	}
	old := uname
	t.Cleanup(func() { uname = old })
	uname = func(*syscall.Utsname) error { return errors.New("no") }
	if k := hostKernel(); k != (Kernel{}) {
		t.Error(k)
	}
	if !strings.HasPrefix(goToSeccomp["amd64"], "SCMP_ARCH_") {
		t.Error("arch map")
	}
}
