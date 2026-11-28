package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/seams"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/testenv"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestMain(m *testing.M) {
	if err := testenv.Gate("host"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

// mountCall is one recorded call of the fake mount.
type mountCall struct {
	src, dst string
	flags    uintptr
}

// fakeMounts replaces every mount syscall with a recorder; fail returns
// the error for a call (nil = success). No real mount is ever made.
func fakeMounts(t *testing.T, fail func(mountCall) error, ro bool) *[]mountCall {
	t.Helper()
	var calls []mountCall
	oldM, oldR := mount, isReadOnly
	mount = func(src, dst, _ string, flags uintptr, _ string) error {
		c := mountCall{src, dst, flags}
		calls = append(calls, c)
		if fail != nil {
			return fail(c)
		}
		return nil
	}
	isReadOnly = func(string) bool { return ro }
	t.Cleanup(func() { mount, isReadOnly = oldM, oldR })
	return &calls
}

// hostLauncher runs the argv directly on the host (no isolation): it tests
// the jail's plumbing, not its isolation.
func hostLauncher(ctx context.Context, l launch) (*exec.Cmd, error) {
	return exec.CommandContext(ctx, l.args[0], l.args[1:]...), nil
}

// newTestBackend is a jail backend whose jails live under t.TempDir(),
// with fake mounts and a host launcher.
func newTestBackend(t *testing.T, binds []Bind) *Backend {
	t.Helper()
	fakeMounts(t, nil, true)
	b, err := New(Config{Binds: binds, TempDir: t.TempDir(), Prefix: "test-jail-", Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	b.launch = hostLauncher
	return b
}

var testBinds = []Bind{{"/usr", "/usr"}}

func TestJailPassesContractWithFakeMounts(t *testing.T) {
	sandboxtest.Contract(t, sandboxtest.Harness{
		New:     func(t *testing.T) sandbox.Backend { return newTestBackend(t, testBinds) },
		Restart: restartJails,
	})
}

// restartJails is a new backend over the same jail directory, as after a
// restart of the caller.
func restartJails(t *testing.T, old sandbox.Backend) sandbox.Backend {
	t.Helper()
	o := old.(*Backend)
	b, err := New(Config{Binds: o.binds, TempDir: o.tmp, Prefix: o.prefix, Logger: o.log})
	if err != nil {
		t.Fatal(err)
	}
	b.launch = o.launch
	return b
}

// The real thing: root in a disposable container only.
func TestJailPassesContractLive(t *testing.T) {
	testenv.RequireDisposableRoot(t)
	sandboxtest.Contract(t, sandboxtest.Harness{
		New: func(t *testing.T) sandbox.Backend {
			b, err := New(Config{TempDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			return b
		},
		Restart: restartJails,
	})
}

func TestNewDefaultsAndValidation(t *testing.T) {
	b, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	if b.tmp != os.TempDir() || b.prefix != DefaultPrefix || b.log == nil || len(b.binds) < 4 {
		t.Fatalf("defaults not applied: %+v", b)
	}
	if b.Name() != Name || !b.Properties().Has(sandbox.PropNestedNamespaces) || b.Properties().Has(sandbox.PropUserNS) {
		t.Fatalf("name/properties: %s %v", b.Name(), b.Properties())
	}
	bad := []Config{
		{Binds: []Bind{{"/proc", "/usr"}}},
		{Binds: []Bind{{"/usr", "/"}}},
		{Binds: []Bind{{"/usr", "usr"}}},
		{TempDir: "rel"},
		{TempDir: "/"},
		{Prefix: "a/b"},
	}
	for _, c := range bad {
		if _, err := New(c); !errors.Is(err, sandbox.ErrInvalidSpec) {
			t.Errorf("%+v accepted: %v", c, err)
		}
	}
}

func TestPreflight(t *testing.T) {
	oldE, oldL := euid, lookPath
	t.Cleanup(func() { euid, lookPath = oldE, oldL })
	b := &Backend{}
	euid = func() int { return 1000 }
	if err := b.Preflight(context.Background()); err == nil {
		t.Fatal("non-root must fail preflight")
	}
	euid = func() int { return 0 }
	lookPath = func(string) (string, error) { return "", errors.New("missing") }
	if err := b.Preflight(context.Background()); err == nil || !strings.Contains(err.Error(), "unshare") {
		t.Fatalf("missing unshare: %v", err)
	}
	lookPath = func(string) (string, error) { return "/usr/bin/unshare", nil }
	if err := b.Preflight(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCreateMountsReadOnlyBindsAndRemoves(t *testing.T) {
	b := newTestBackend(t, testBinds)
	calls := fakeMounts(t, nil, true)
	src := t.TempDir()
	s := sandbox.Spec{Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: src, Target: "/cache"}}}
	sb, err := b.Create(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	dir := sb.(*jail).Dir()
	if !strings.HasPrefix(filepath.Base(dir), "test-jail-") || sb.ID() != filepath.Base(dir) {
		t.Fatalf("dir %s id %s", dir, sb.ID())
	}
	for _, d := range []string{"proc", "tmp", "dev/null", "usr", "cache"} {
		if _, err := os.Stat(filepath.Join(dir, d)); err != nil {
			t.Errorf("missing %s: %v", d, err)
		}
	}
	var roUsr, rwCache bool
	for _, c := range *calls {
		if c.dst == filepath.Join(dir, "usr") && c.flags&syscall.MS_RDONLY != 0 {
			roUsr = true
		}
		if c.src == src && c.dst == filepath.Join(dir, "cache") && c.flags == syscall.MS_BIND {
			rwCache = true
		}
		if c.dst == filepath.Join(dir, "cache") && c.flags&syscall.MS_RDONLY != 0 {
			t.Error("read-write spec mount was remounted read-only")
		}
	}
	if !roUsr || !rwCache {
		t.Fatalf("binds: ro usr=%v rw cache=%v calls=%v", roUsr, rwCache, *calls)
	}
	if err := sb.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("jail not removed: %v", err)
	}
}

// Fail closed: a bind that stays writable must abort the jail (2026-10-29).
func TestCreateFailsClosedOnWritableBind(t *testing.T) {
	b := newTestBackend(t, testBinds)
	cases := map[string]func(t *testing.T){
		"remount fails": func(t *testing.T) {
			fakeMounts(t, func(c mountCall) error {
				if c.flags&syscall.MS_RDONLY != 0 {
					return errors.New("EPERM")
				}
				return nil
			}, true)
		},
		"still writable": func(t *testing.T) { fakeMounts(t, nil, false) },
		"bind fails":     func(t *testing.T) { fakeMounts(t, func(c mountCall) error { return failOn(c, "/usr") }, true) },
		"self fails":     func(t *testing.T) { fakeMounts(t, func(c mountCall) error { return failOn(c, b.tmp) }, true) },
	}
	for name, install := range cases {
		t.Run(name, func(t *testing.T) {
			install(t)
			if _, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"}); err == nil {
				t.Fatal("create must fail")
			}
			if left, _ := filepath.Glob(filepath.Join(b.tmp, "test-jail-*")); len(left) != 0 {
				t.Fatalf("failed create left jails: %v", left)
			}
		})
	}
}

func failOn(c mountCall, src string) error {
	if strings.HasPrefix(c.src, src) && c.flags == syscall.MS_BIND {
		return errors.New("EPERM")
	}
	return nil
}

// Every mount step fails closed, the device binds and make-private too
// (RFC 056).
func TestCreateFailsClosedOnDeviceAndPrivateFailures(t *testing.T) {
	b := newTestBackend(t, testBinds)
	for name, fail := range map[string]func(c mountCall) bool{
		"device":  func(c mountCall) bool { return strings.HasPrefix(c.src, "/dev/") },
		"private": func(c mountCall) bool { return c.flags&syscall.MS_PRIVATE != 0 },
	} {
		t.Run(name, func(t *testing.T) {
			fakeMounts(t, func(c mountCall) error {
				if fail(c) {
					return errors.New("EPERM")
				}
				return nil
			}, true)
			if _, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"}); err == nil {
				t.Fatal("create must fail")
			}
			if left, _ := filepath.Glob(filepath.Join(b.tmp, "test-jail-*")); len(left) != 0 {
				t.Fatalf("failed create left jails: %v", left)
			}
		})
	}
}

func TestCreateRejectsBadSpecs(t *testing.T) {
	b := newTestBackend(t, testBinds)
	tmp := b.tmp
	bad := map[string]sandbox.Spec{
		"limits":       {Owner: "o", Name: "n", Limits: sandbox.Limits{Pids: 1}},
		"over proc":    {Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: "/srv", Target: "/proc"}}},
		"under usr":    {Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: "/srv", Target: "/usr/x"}}},
		"source root":  {Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: "/", Target: "/srv"}}},
		"source base":  {Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: tmp, Target: "/srv"}}},
		"holding base": {Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: filepath.Dir(tmp), Target: "/srv"}}},
	}
	for name, s := range bad {
		if _, err := b.Create(context.Background(), s); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

func TestCreateDirFailure(t *testing.T) {
	b := newTestBackend(t, testBinds)
	b.tmp = filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(b.tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"}); err == nil {
		t.Fatal("create under a file must fail")
	}
}

func TestLayoutFailure(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "proc"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := layout(dir, nil, nil); err == nil {
		t.Fatal("proc as a file must fail")
	}
	dir = t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "dev", "null"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := layout(dir, nil, nil); err == nil {
		t.Fatal("dev/null as a dir must fail")
	}
}

// A layout failure after the jail dir exists must remove the jail again.
func TestCreateLayoutFailureCleansUp(t *testing.T) {
	b := newTestBackend(t, testBinds)
	// A path component longer than NAME_MAX cannot be created.
	s := sandbox.Spec{Owner: "o", Name: "n", Mounts: []sandbox.Mount{{Source: t.TempDir(), Target: "/" + strings.Repeat("a", 300)}}}
	if _, err := b.Create(context.Background(), s); err == nil {
		t.Fatal("over-long mount target must fail layout")
	}
	if left, _ := filepath.Glob(filepath.Join(b.tmp, "test-jail-*")); len(left) != 0 {
		t.Fatalf("failed create left jails: %v", left)
	}
}

func TestExecRunsSeparatesAndRejects(t *testing.T) {
	b := newTestBackend(t, testBinds)
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	checkStreams(t, sb)
	if got, _ := os.ReadFile(filepath.Join(sb.(*jail).Dir(), "etc/f")); string(got) != "x" {
		t.Fatalf("file not written: %q", got)
	}
	for name, p := range map[string]sandbox.ProcessSpec{
		"stdin":   {Args: []string{"true"}, Stdin: strings.NewReader("x")},
		"empty":   {},
		"path":    {Args: []string{"/bin/true"}},
		"dotdot":  {Args: []string{".."}},
		"no such": {Args: []string{"no-such-command-xyz"}},
	} {
		if _, err := sb.Exec(context.Background(), p); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	pr, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := pr.Wait(context.Background()); err != nil || st.Code != 0 {
		t.Fatalf("nil stdout: %v %v", st, err)
	}
	if err := pr.Signal(syscall.SIGTERM); !errors.Is(err, os.ErrProcessDone) {
		t.Fatalf("signal after exit: %v", err)
	}
}

// checkStreams: stderr is separate, or merged into stdout when no Stderr
// writer is given; files are written before the command starts.
func checkStreams(t *testing.T, sb sandbox.Sandbox) {
	t.Helper()
	script := sandbox.ProcessSpec{
		Args: []string{"sh", "-c", "echo out; echo err >&2; exit 4"}, Env: []string{"PATH=/usr/bin:/bin"},
		Files: map[string]string{"etc/f": "x"},
	}
	res, err := sandbox.Run(context.Background(), sb, script, sandbox.RunOptions{})
	if err != nil || res.ExitCode != 4 || strings.TrimSpace(res.Stdout) != "out" || strings.TrimSpace(res.Stderr) != "err" {
		t.Fatalf("separate: %v %+v", err, res)
	}
	res, err = sandbox.Run(context.Background(), sb, script, sandbox.RunOptions{MergeStderr: true})
	if err != nil || !strings.Contains(res.Stdout, "out") || !strings.Contains(res.Stdout, "err") || res.Stderr != "" {
		t.Fatalf("merged: %v %+v", err, res)
	}
}

func TestLauncherError(t *testing.T) {
	b := newTestBackend(t, testBinds)
	b.launch = func(context.Context, launch) (*exec.Cmd, error) { return nil, errors.New("nope") }
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n", Network: sandbox.NetworkHost})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	if _, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"true"}}); err == nil {
		t.Fatal("launcher error must surface")
	}
	b.launch = func(ctx context.Context, _ launch) (*exec.Cmd, error) {
		return exec.CommandContext(ctx, filepath.Join(t.TempDir(), "missing")), nil
	}
	if _, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"true"}}); err == nil {
		t.Fatal("start error must surface")
	}
}

func TestStopWaitAndKill(t *testing.T) {
	b := newTestBackend(t, testBinds)
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	// Ignores SIGTERM, so Stop has to escalate to SIGKILL after grace.
	pr, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"sh", "-c", "trap '' TERM; exec sleep 30"}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	if _, err := sb.Wait(ctx); err == nil {
		t.Fatal("wait before stop must time out")
	}
	cancel()
	start := time.Now()
	if err := sb.Stop(context.Background(), 100*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("stop did not kill")
	}
	if st, _ := pr.Wait(context.Background()); st.Code == 0 {
		t.Fatalf("killed process reported %v", st)
	}
	if _, err := sb.Wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"true"}}); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("exec after stop: %v", err)
	}
	if err := sb.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(context.Background(), 0); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("stop after remove: %v", err)
	}
}

func TestTerminateHonoursContext(t *testing.T) {
	b := newTestBackend(t, testBinds)
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"sh", "-c", "trap '' TERM; exec sleep 30"}}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sb.Stop(ctx, time.Hour); err != nil {
		t.Fatal(err)
	}
	_ = sb.Remove(context.Background())
}

// The fault seam runs at teardown with the recorded mounts; dropping them
// must still end in a removed jail (the real mount table is re-checked).
func TestTeardownFaultSeam(t *testing.T) {
	b := newTestBackend(t, testBinds)
	var seen []string
	seams.TeardownFault = func(stage, dir string, mounts []string) []string {
		if stage != FaultStage {
			t.Errorf("stage %q", stage)
		}
		seen = mounts
		return nil
	}
	t.Cleanup(func() { seams.TeardownFault = nil })
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(seen) == 0 {
		t.Fatal("fault did not see the recorded mounts")
	}
}

// Unmount failures are logged; teardown then refuses to remove while the
// mount table still shows a mount.
func TestTeardownLeavesJailWhenMountsStay(t *testing.T) {
	b := newTestBackend(t, testBinds)
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	dir := sb.(*jail).Dir()
	f := filepath.Join(t.TempDir(), "mountinfo")
	line := "36 1 0:30 / " + filepath.Join(dir, "usr") + " ro - ext4 /dev/sda1 ro\n"
	if err := os.WriteFile(f, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	old := seams.MountInfoPath
	seams.MountInfoPath = f
	t.Cleanup(func() { seams.MountInfoPath = old })
	var logs bytes.Buffer
	b.log = slog.New(slog.NewTextHandler(&logs, nil))
	if err := sb.Remove(context.Background()); err == nil || !strings.Contains(err.Error(), "left in place") {
		t.Fatalf("want refusal, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "usr")); err != nil {
		t.Fatalf("nothing may be removed: %v", err)
	}
	if !strings.Contains(logs.String(), "unmount failed") {
		t.Fatalf("unmount failure not logged: %s", logs.String())
	}
}
