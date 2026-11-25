package seccomp

import (
	"fmt"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Env is what a profile's conditions are checked against.
type Env struct {
	Arch   string   // Go architecture (runtime.GOARCH)
	Caps   []string // capabilities in the bounding set, e.g. CAP_SYS_ADMIN
	Kernel Kernel   // zero = unknown: rules that need a minimum kernel are dropped
}

// Kernel is a kernel major.minor version.
type Kernel struct{ Major, Minor int }

// HostEnv is the environment of this host with the given capabilities.
func HostEnv(caps []string) Env {
	return Env{Arch: runtime.GOARCH, Caps: caps, Kernel: hostKernel()}
}

// uname is syscall.Uname; a variable for tests.
var uname = syscall.Uname

func hostKernel() Kernel {
	var u syscall.Utsname
	if err := uname(&u); err != nil {
		return Kernel{}
	}
	var b strings.Builder
	for _, c := range u.Release {
		if c == 0 {
			break
		}
		b.WriteByte(byte(c))
	}
	k, _ := ParseKernel(b.String())
	return k
}

// ParseKernel reads "6.8.0-147-generic" or "4.8" as major.minor.
func ParseKernel(s string) (Kernel, error) {
	parts := strings.SplitN(s, ".", 3)
	if len(parts) < 2 {
		return Kernel{}, fmt.Errorf("kernel version %q: want major.minor", s)
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(strings.TrimRightFunc(parts[1], func(r rune) bool { return r < '0' || r > '9' }))
	if err1 != nil || err2 != nil {
		return Kernel{}, fmt.Errorf("kernel version %q: want major.minor", s)
	}
	return Kernel{major, minor}, nil
}

func (k Kernel) atLeast(o Kernel) bool {
	return k.Major > o.Major || (k.Major == o.Major && k.Minor >= o.Minor)
}

// goToSeccomp maps Go architectures to libseccomp's; Docker's rule
// conditions use the Go-style names (amd64, arm64, s390x, ...).
var goToSeccomp = map[string]string{
	"amd64": "SCMP_ARCH_X86_64", "386": "SCMP_ARCH_X86", "arm64": "SCMP_ARCH_AARCH64", "arm": "SCMP_ARCH_ARM",
	"s390x": "SCMP_ARCH_S390X", "ppc64le": "SCMP_ARCH_PPC64LE", "riscv64": "SCMP_ARCH_RISCV64",
	"loong64": "SCMP_ARCH_LOONGARCH64",
}

// ruleArch is the name rule conditions use for a Go architecture.
func ruleArch(goArch string) string {
	if goArch == "386" {
		return "x86"
	}
	return goArch
}

// Resolve evaluates p's conditions for e, as Docker does before handing the
// filter to the runtime, and returns the OCI section.
func Resolve(p Profile, e Env) (*Linux, error) {
	out := &Linux{DefaultAction: p.DefaultAction, DefaultErrnoRet: p.DefaultErrnoRet, Architectures: p.Architectures}
	if len(p.ArchMap) > 0 {
		native := goToSeccomp[e.Arch]
		for _, a := range p.ArchMap {
			if a.Arch == native {
				out.Architectures = append(append(out.Architectures, a.Arch), a.SubArch...)
			}
		}
	}
	for _, r := range p.Syscalls {
		ok, err := r.applies(e)
		if err != nil {
			return nil, err
		}
		if ok {
			out.Syscalls = append(out.Syscalls, Syscall{Names: r.Names, Action: r.Action, ErrnoRet: r.ErrnoRet, Args: r.Args})
		}
	}
	return out, nil
}

func (r Rule) applies(e Env) (bool, error) {
	arch := ruleArch(e.Arch)
	if len(r.Includes.Arches) > 0 && !slices.Contains(r.Includes.Arches, arch) {
		return false, nil
	}
	if slices.Contains(r.Excludes.Arches, arch) {
		return false, nil
	}
	for _, c := range r.Includes.Caps {
		if !slices.Contains(e.Caps, c) {
			return false, nil
		}
	}
	for _, c := range r.Excludes.Caps {
		if slices.Contains(e.Caps, c) {
			return false, nil
		}
	}
	return r.kernelApplies(e.Kernel)
}

func (r Rule) kernelApplies(k Kernel) (bool, error) {
	for _, c := range []struct {
		v       string
		include bool
	}{{r.Includes.MinKernel, true}, {r.Excludes.MinKernel, false}} {
		if c.v == "" {
			continue
		}
		minK, err := ParseKernel(c.v)
		if err != nil {
			return false, fmt.Errorf("seccomp rule %v: %w", r.Names, err)
		}
		if k == (Kernel{}) || k.atLeast(minK) != c.include {
			return false, nil
		}
	}
	return true, nil
}
