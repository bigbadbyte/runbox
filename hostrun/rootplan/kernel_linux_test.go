//go:build linux

package rootplan

import (
	"errors"
	"slices"
	"strings"
	"syscall"
	"testing"
)

// fakeKernel records the calls; fail names one call that errors.
type fakeKernel struct {
	calls []string
	fail  string
}

func (f *fakeKernel) do(call string) error {
	f.calls = append(f.calls, call)
	if f.fail != "" && strings.HasPrefix(call, f.fail) {
		return errors.New("boom")
	}
	return nil
}

func useFake(t *testing.T, fail string) *fakeKernel {
	t.Helper()
	f := &fakeKernel{fail: fail}
	old := kernel
	t.Cleanup(func() { kernel = old })
	kernel.mount = func(src, tgt, fs string, _ uintptr, _ string) error {
		return f.do("mount " + src + " " + tgt + " " + fs)
	}
	kernel.unmount = func(tgt string, _ int) error { return f.do("unmount " + tgt) }
	kernel.statfs = func(p string, st *syscall.Statfs_t) error {
		st.Flags = syscall.MS_NOSUID | syscall.MS_RDONLY
		return f.do("statfs " + p)
	}
	kernel.chdir = func(p string) error { return f.do("chdir " + p) }
	kernel.pivotRoot = func(string, string) error { return f.do("pivot") }
	kernel.sethostname = func(n []byte) error { return f.do("hostname " + string(n)) }
	kernel.capDrop = func(uintptr) error { return f.do("capdrop") }
	kernel.exec = func(argv0 string, _, _ []string) error { return f.do("exec " + argv0) }
	return f
}

func enterSpec(t *testing.T) Spec {
	t.Helper()
	return Spec{
		Root: t.TempDir(), Hostname: "r1", Argv: []string{"/e"},
		Binds: []Bind{{Source: "/etc", Target: "/opt/ro", ReadOnly: true}},
	}
}

// Enter runs the plan in order: mounts, read-only remount, pivot, hostname,
// capability drops, exec.
func TestEnterRunsPlan(t *testing.T) {
	f := useFake(t, "")
	s := enterSpec(t)
	if err := Enter(s); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"statfs " + s.Root + "/opt/ro", "pivot", "unmount .", "chdir /", "hostname r1", "capdrop", "exec /e"} {
		if !slices.Contains(f.calls, want) {
			t.Errorf("no %q in %v", want, f.calls)
		}
	}
	if last := f.calls[len(f.calls)-1]; last != "exec /e" {
		t.Fatalf("exec not last: %v", f.calls)
	}
	if n := strings.Count(strings.Join(f.calls, "\n"), "capdrop"); n != len(droppedCaps) {
		t.Fatalf("capdrops %d", n)
	}
}

// Each failing call stops Enter with its error.
func TestEnterFailures(t *testing.T) {
	for _, fail := range []string{"mount", "statfs", "chdir", "pivot", "unmount", "hostname", "capdrop", "exec"} {
		useFake(t, fail)
		if err := Enter(enterSpec(t)); err == nil {
			t.Errorf("%s: no error", fail)
		}
	}
	useFake(t, "")
	s := enterSpec(t)
	s.Argv = []string{"no-such-entrypoint"}
	s.Env = []string{"PATH=" + t.TempDir()}
	if err := Enter(s); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("lookPath: %v", err)
	}
	if err := touch(s.Root + "/file/x"); err != nil {
		t.Fatal(err)
	}
	if err := touch(s.Root + "/file/x/y"); err == nil {
		t.Fatal("touch below a file")
	}
}

// Unprivileged, the kernel refuses the drop (EPERM is reported).
func TestCapDropUnprivileged(t *testing.T) {
	if syscall.Geteuid() == 0 {
		t.Skip("as root it would really drop the capability from this process")
	}
	if err := capDrop(capSysBoot); !errors.Is(err, syscall.EPERM) {
		t.Fatalf("got %v", err)
	}
}
