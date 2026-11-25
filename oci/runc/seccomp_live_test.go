package runc

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/testenv"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/seccomp"
)

// probeEnv makes the test binary, run inside a sandbox, try the syscalls
// the default filter must refuse and print one "name=errno" line each.
const probeEnv = "SANDBOX_SECCOMP_PROBE"

// Syscall numbers (amd64) the syscall package does not name.
const (
	sysKeyctl     = 250
	sysKexecLoad  = 246
	keyctlGetID   = 0
	keySpecThread = -1
)

func init() {
	if os.Getenv(probeEnv) == "1" {
		os.Exit(probe())
	}
}

func probe() int {
	calls := []struct {
		name string
		call func() syscall.Errno
	}{
		{"unshare", func() syscall.Errno { return rawErr(syscall.SYS_UNSHARE, syscall.CLONE_NEWUSER, 0, 0) }},
		{"keyctl", func() syscall.Errno { return rawErr(sysKeyctl, keyctlGetID, keySpecThread&0xffffffff, 1) }},
		{"kexec_load", func() syscall.Errno { return rawErr(sysKexecLoad, 0, 0, 0) }},
		{"getpid", func() syscall.Errno { return rawErr(syscall.SYS_GETPID, 0, 0, 0) }},
	}
	for _, c := range calls {
		fmt.Printf("%s=%d\n", c.name, int(c.call()))
	}
	return 0
}

func rawErr(nr, a1, a2, a3 uintptr) syscall.Errno {
	_, _, e := syscall.RawSyscall(nr, a1, a2, a3)
	return e
}

// The default profile refuses unshare, keyctl and kexec_load with EPERM in
// a real runc container; under an allow-all profile unshare and keyctl get
// through, so the refusal is the filter's (RFC 056).
func TestSeccompLive(t *testing.T) {
	if os.Getenv("WISP_TEST_OCI") == "" {
		t.Skip("set WISP_TEST_OCI=1 to run live OCI runtime tests (needs runc + root)")
	}
	testenv.RequireDisposableRoot(t)
	eperm := fmt.Sprint(int(syscall.EPERM))
	out := probeIn(t, "seccomp-default", nil)
	for _, n := range []string{"unshare", "keyctl", "kexec_load"} {
		if !strings.Contains(out, n+"="+eperm+"\n") {
			t.Errorf("default filter: %s not EPERM", n)
		}
	}
	if !strings.Contains(out, "getpid=0\n") {
		t.Error("default filter: getpid refused")
	}
	open := seccomp.Profile{DefaultAction: seccomp.ActAllow}
	out = probeIn(t, "seccomp-open", &open)
	for _, n := range []string{"unshare", "keyctl"} {
		if strings.Contains(out, n+"="+eperm+"\n") {
			t.Errorf("allow-all: %s still EPERM, so the default result proves nothing", n)
		}
	}
}

// probeIn runs this test binary as the probe in a fresh runc sandbox (name) under
// profile p (nil = default) and returns its output.
func probeIn(t *testing.T, name string, p *seccomp.Profile) string {
	t.Helper()
	idMap, err := sandboxtest.IDMap(sandboxtest.SelfUIDMap, 15000)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(Config{TempDir: sandboxtest.TraversableTempDir(t), Seccomp: p})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Preflight(context.Background()); err != nil {
		t.Skip(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	probeDir := sandboxtest.TraversableTempDir(t)
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(probeDir, "probe"), data, 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	sb, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: name, RootFS: sandbox.RootFS{ReadOnly: true},
		UIDMap: idMap, GIDMap: idMap, Mounts: []sandbox.Mount{{Source: probeDir, Target: "/probe", ReadOnly: true}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	var stdout, stderr bytes.Buffer
	pr, err := sb.Exec(ctx, sandbox.ProcessSpec{Args: []string{"/probe/probe"}, Env: []string{probeEnv + "=1"}, Stdout: &stdout, Stderr: &stderr})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := pr.Wait(ctx); err != nil || st.Code != 0 {
		t.Fatalf("probe: %+v %v: %s", st, err, stderr.String())
	}
	t.Logf("%s:\n%s", name, stdout.String())
	return stdout.String()
}
