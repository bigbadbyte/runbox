package runc

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/testenv"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/seccomp"
)

func TestMain(m *testing.M) {
	if err := testenv.Gate("runc"); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	pollInterval = 5 * time.Millisecond
	os.Exit(m.Run())
}

// fakeRuntime is a runc stand-in: "run" marks the container alive, "state"
// reports it, "kill"/"delete" end it, "exec" runs the command on the host
// (no isolation: it tests the driver's plumbing). Every call is logged.
// A file "stubborn" in the state dir makes SIGTERM kills ignored; "fail-run"
// makes run fail.
const fakeRuntime = `#!/bin/sh
echo "$*" >> "$FAKE_RUNC_LOG"
[ "$1" = --root ] || exit 2
root=$2; shift 2; sub=$1; shift
case $sub in
run)
  [ -e "$root/../fail-run" ] && { echo "boom" >&2; exit 1; }
  touch "$root/alive" ;;
state)
  [ -e "$root/alive" ] || { echo "not found" >&2; exit 1; }
  echo '{"status":"running"}' ;;
kill)
  [ "$3" = 15 ] && [ -e "$root/../stubborn" ] && exit 0
  rm -f "$root/alive" ;;
delete)
  rm -f "$root/alive" ;;
exec)
  shift 2
  while [ "$1" = --env ]; do export "$2"; shift 2; done
  shift
  exec "$@" ;;
*) exit 2 ;;
esac
`

// fakeMounts replaces the mount syscall with a recorder.
func fakeMounts(t *testing.T, fail func(src, dst, fstype string, flags uintptr) error) *[]string {
	t.Helper()
	var calls []string
	old := mount
	mount = func(src, dst, fstype string, flags uintptr, data string) error {
		calls = append(calls, fmt.Sprintf("%s %s %s %d %s", src, dst, fstype, flags, data))
		if fail != nil {
			return fail(src, dst, fstype, flags)
		}
		return nil
	}
	t.Cleanup(func() { mount = old })
	return &calls
}

type env struct {
	b   *Backend
	log string // runtime call log
	tmp string
}

func newEnv(t *testing.T) *env {
	t.Helper()
	fakeMounts(t, nil)
	dir := t.TempDir()
	rt := filepath.Join(dir, "fake-runc")
	if err := os.WriteFile(rt, []byte(fakeRuntime), 0o755); err != nil {
		t.Fatal(err)
	}
	e := &env{log: filepath.Join(dir, "calls.log"), tmp: filepath.Join(dir, "tmp")}
	if err := os.Mkdir(e.tmp, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FAKE_RUNC_LOG", e.log)
	b, err := New(Config{
		Runtime: rt, TempDir: e.tmp, Prefix: "t-oci-", IDPrefix: "t-", Hostname: "h", CgroupParent: "/t",
		HostBinds: []string{"/usr"}, Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	e.b = b
	return e
}

func (e *env) calls(t *testing.T) string {
	t.Helper()
	b, _ := os.ReadFile(e.log)
	return string(b)
}

func spec(name string) sandbox.Spec { return sandbox.Spec{Owner: "o", Name: name} }

func TestPassesContractWithFakeRuntime(t *testing.T) {
	sandboxtest.Contract(t, sandboxtest.Harness{
		New:     func(t *testing.T) sandbox.Backend { return newEnv(t).b },
		Restart: restartRunc,
	})
}

// restartRunc is a new backend over the same temp dir, as after a restart.
func restartRunc(t *testing.T, old sandbox.Backend) sandbox.Backend {
	t.Helper()
	b, err := New(old.(*Backend).cfg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The real thing: root + runc in a disposable container, opted in.
func TestPassesContractLive(t *testing.T) {
	if os.Getenv("WISP_TEST_OCI") == "" {
		t.Skip("set WISP_TEST_OCI=1 to run live OCI runtime tests (needs runc + root)")
	}
	testenv.RequireDisposableRoot(t)
	idMap, err := sandboxtest.IDMap(sandboxtest.SelfUIDMap, 15000)
	if err != nil {
		t.Fatal(err)
	}
	sandboxtest.Contract(t, sandboxtest.Harness{
		New: func(t *testing.T) sandbox.Backend {
			b, err := New(Config{TempDir: sandboxtest.TraversableTempDir(t)})
			if err != nil {
				t.Fatal(err)
			}
			if err := b.Preflight(context.Background()); err != nil {
				t.Skip(err)
			}
			return b
		},
		Spec: func(owner, name string) sandbox.Spec {
			return sandbox.Spec{Owner: owner, Name: name, RootFS: sandbox.RootFS{ReadOnly: true},
				UIDMap: idMap, GIDMap: idMap}
		},
		Restart: restartRunc,
	})
}

func TestNewDefaultsAndValidation(t *testing.T) {
	b, err := New(Config{})
	if err != nil {
		t.Fatal(err)
	}
	c := b.cfg
	if c.Runtime != DefaultRuntime || c.TempDir != os.TempDir() || c.Prefix != DefaultPrefix || c.IDPrefix != DefaultIDPrefix ||
		c.Hostname != DefaultHostname || c.CgroupParent != DefaultCgroupParent || c.Logger == nil || c.HostBinds == nil {
		t.Fatalf("defaults: %+v", c)
	}
	if b.Name() != Name || !b.Properties().Has(sandbox.PropUserNS) {
		t.Fatalf("name/properties: %s %v", b.Name(), b.Properties())
	}
	for _, bad := range []Config{
		{TempDir: "rel"}, {TempDir: "/"}, {Prefix: "a/b"}, {IDPrefix: "a/b"},
		{CgroupParent: "rel"}, {HostBinds: []string{"/"}}, {HostBinds: []string{"usr"}},
	} {
		if _, err := New(bad); !errors.Is(err, sandbox.ErrInvalidSpec) {
			t.Errorf("%+v accepted: %v", bad, err)
		}
	}
}

// The default seccomp profile gives syscall_filter; an allow-all one does
// not; a profile that cannot be resolved is refused.
func TestSeccompConfig(t *testing.T) {
	b, err := New(Config{})
	if err != nil || !b.Properties().Has(sandbox.PropSyscallFilter) || b.filter == nil || b.filter.DefaultAction != seccomp.ActErrno {
		t.Fatalf("default: %v %v", b, err)
	}
	open := seccomp.Profile{DefaultAction: seccomp.ActAllow}
	if b, err := New(Config{Seccomp: &open}); err != nil || b.Properties().Has(sandbox.PropSyscallFilter) {
		t.Fatalf("allow-all profile: %v %v", b, err)
	}
	bad := seccomp.Profile{DefaultAction: seccomp.ActErrno, Syscalls: []seccomp.Rule{{Names: []string{"x"}, Action: seccomp.ActAllow,
		Includes: seccomp.Filter{MinKernel: "x"}}}}
	if _, err := New(Config{Seccomp: &bad}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("unresolvable profile: %v", err)
	}
}

func TestDefaultHostBindsSkipMissing(t *testing.T) {
	old := stat
	t.Cleanup(func() { stat = old })
	stat = func(p string) (os.FileInfo, error) {
		if p == "/lib64" {
			return nil, os.ErrNotExist
		}
		return nil, nil
	}
	if got := withDefaults(Config{}).HostBinds; strings.Join(got, " ") != "/bin /usr /lib /etc" {
		t.Fatalf("host binds %v", got)
	}
}

func TestPreflight(t *testing.T) {
	oldE, oldL := euid, lookPath
	t.Cleanup(func() { euid, lookPath = oldE, oldL })
	b := &Backend{cfg: Config{Runtime: "runc"}}
	euid = func() int { return 1000 }
	if err := b.Preflight(context.Background()); err == nil {
		t.Fatal("non-root must fail")
	}
	euid = func() int { return 0 }
	lookPath = func(string) (string, error) { return "", errors.New("missing") }
	if err := b.Preflight(context.Background()); err == nil || !strings.Contains(err.Error(), "runc") {
		t.Fatalf("missing runtime: %v", err)
	}
	lookPath = func(string) (string, error) { return "/usr/bin/runc", nil }
	if err := b.Preflight(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestCreateExecRemove(t *testing.T) {
	e := newEnv(t)
	data := t.TempDir()
	s := spec("acme")
	s.Mounts = []sandbox.Mount{{Source: data, Target: "/data"}}
	s.Limits = sandbox.Limits{Pids: 10}
	sb, err := e.b.Create(context.Background(), s)
	if err != nil {
		t.Fatal(err)
	}
	c := sb.(*Container)
	dir := c.Dir()
	if sb.ID() != "t-acme" || !strings.HasPrefix(filepath.Base(dir), "t-oci-t-acme-") || !c.Started() {
		t.Fatalf("id %s dir %s", sb.ID(), dir)
	}
	for _, d := range []string{"config.json", "rootfs/usr", "rootfs/data", "rootfs/dev/pts"} {
		if _, err := os.Stat(filepath.Join(dir, d)); err != nil {
			t.Errorf("missing %s: %v", d, err)
		}
	}
	var out, errb bytes.Buffer
	pr, err := sb.Exec(context.Background(), sandbox.ProcessSpec{
		Args: []string{"sh", "-c", "read x; echo $x-$FOO; echo e >&2; exit 5"}, Env: []string{"FOO=bar"},
		Stdin: strings.NewReader("in\n"), Stdout: &out, Stderr: &errb,
	})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := pr.Wait(context.Background()); err != nil || st.Code != 5 || out.String() != "in-bar\n" || errb.String() != "e\n" {
		t.Fatalf("exec: %v %v out=%q err=%q", st, err, out.String(), errb.String())
	}
	if !strings.Contains(e.calls(t), "exec --cwd / --env FOO=bar t-acme sh -c") {
		t.Fatalf("exec argv: %s", e.calls(t))
	}
	if _, err := e.b.Create(context.Background(), s); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("duplicate name accepted: %v", err)
	}
	if err := sb.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) || c.Dir() != "" {
		t.Fatalf("bundle not removed: %v", err)
	}
	if !strings.Contains(e.calls(t), "delete --force t-acme") {
		t.Fatalf("no delete: %s", e.calls(t))
	}
	if err := c.Start(context.Background()); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("start after remove: %v", err)
	}
	if _, err := e.b.Create(context.Background(), s); err != nil {
		t.Fatalf("name must be free again after remove: %v", err)
	}
}

func TestExecRejects(t *testing.T) {
	e := newEnv(t)
	c, err := e.b.Provision(spec("x"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Remove(context.Background()) })
	if _, err := c.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"true"}}); err == nil {
		t.Fatal("exec before start must fail")
	}
	if _, err := c.Exec(context.Background(), sandbox.ProcessSpec{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("empty argv: %v", err)
	}
	files := sandbox.ProcessSpec{Args: []string{"true"}, Files: map[string]string{"a": "b"}}
	if _, err := c.Exec(context.Background(), files); !errors.Is(err, sandbox.ErrUnsupported) {
		t.Fatalf("files: %v", err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if strings.Count(e.calls(t), " run ") != 1 {
		t.Fatalf("run must happen once: %s", e.calls(t))
	}
	pr, err := c.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"true"}})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := pr.Wait(context.Background()); err != nil || st.Code != 0 {
		t.Fatalf("nil writers: %v %v", st, err)
	}
}

func TestBundleSpecMapping(t *testing.T) {
	e := newEnv(t)
	s := spec("m")
	s.Init = []string{"/init"}
	s.Network = sandbox.NetworkHost
	s.RootFS = sandbox.RootFS{Dir: t.TempDir(), ReadOnly: true}
	c := newContainer(e.b, s, "t-m")
	bs := c.bundleSpec("/r")
	if bs.Seccomp == nil || bs.Seccomp != e.b.filter {
		t.Fatal("bundle spec lacks the backend's seccomp filter")
	}
	if bs.Hostname != "h" || bs.CgroupsPath != "/t/t-m" || bs.Args[0] != "/init" || bs.Network != sandbox.NetworkHost ||
		bs.HostBinds != nil || !bs.ReadonlyRoot || bs.RootfsPath != "/r" {
		t.Fatalf("bundle spec %+v", bs)
	}
	bs = newContainer(e.b, spec("k"), "t-k").bundleSpec("/r")
	if strings.Join(bs.Args, " ") != strings.Join(KeepaliveArgs, " ") || len(bs.HostBinds) != 1 || bs.Network != sandbox.NetworkNone {
		t.Fatalf("defaults %+v", bs)
	}
}

func TestImageOverlay(t *testing.T) {
	e := newEnv(t)
	calls := fakeMounts(t, nil)
	img := t.TempDir()
	s := spec("img")
	s.RootFS.Dir = img
	c, err := e.b.Provision(s)
	if err != nil {
		t.Fatal(err)
	}
	dir := c.Dir()
	joined := strings.Join(*calls, "\n")
	want := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", img, filepath.Join(dir, "upper"), filepath.Join(dir, "work"))
	if !strings.Contains(joined, "overlay "+filepath.Join(dir, "rootfs")+" overlay 0 "+want) || !strings.Contains(joined, "tmpfs "+dir+" tmpfs") {
		t.Fatalf("mounts: %s", joined)
	}
	if len(c.mounts) != 2 {
		t.Fatalf("recorded mounts %v", c.mounts)
	}
	if err := c.Remove(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestProvisionFailures(t *testing.T) {
	e := newEnv(t)
	s := spec("ov")
	s.RootFS.Dir = t.TempDir()
	fakeMounts(t, func(_, _, fstype string, _ uintptr) error {
		if fstype == "overlay" {
			return errors.New("EPERM")
		}
		return nil
	})
	if _, err := e.b.Provision(s); err == nil || !strings.Contains(err.Error(), "overlay") {
		t.Fatalf("overlay failure: %v", err)
	}
	s = spec("long")
	s.Mounts = []sandbox.Mount{{Source: t.TempDir(), Target: "/" + strings.Repeat("a", 300)}}
	if _, err := e.b.Provision(s); err == nil {
		t.Fatal("over-long mount target must fail")
	}
	if left, _ := filepath.Glob(filepath.Join(e.tmp, "t-oci-*")); len(left) != 0 {
		t.Fatalf("failed provisions left bundles: %v", left)
	}
	if _, err := e.b.Provision(spec("ov")); err != nil {
		t.Fatalf("failed provision must release the name: %v", err)
	}
	e.b.cfg.TempDir = filepath.Join(e.tmp, "missing")
	if _, err := e.b.Provision(spec("nodir")); err == nil {
		t.Fatal("missing temp dir must fail")
	}
}

func TestTmpfsFailuresAreNonFatal(t *testing.T) {
	e := newEnv(t)
	var logs bytes.Buffer
	e.b.cfg.Logger = slog.New(slog.NewTextHandler(&logs, nil))
	fakeMounts(t, func(_, _, fstype string, flags uintptr) error {
		if flags&syscall.MS_PRIVATE != 0 {
			return errors.New("EPERM")
		}
		return nil
	})
	c, err := e.b.Provision(spec("priv"))
	if err != nil {
		t.Fatal(err)
	}
	_ = c.Remove(context.Background())
	fakeMounts(t, func(_, _, fstype string, _ uintptr) error { return errors.New("EPERM") })
	c, err = e.b.Provision(spec("tmpfs"))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.mounts) != 0 {
		t.Fatalf("failed tmpfs recorded: %v", c.mounts)
	}
	_ = c.Remove(context.Background())
	for _, w := range []string{"make-private failed", "tmpfs mount failed"} {
		if !strings.Contains(logs.String(), w) {
			t.Errorf("log lacks %q", w)
		}
	}
}

func TestRunFailureCleansUp(t *testing.T) {
	e := newEnv(t)
	if err := os.WriteFile(filepath.Join(e.tmp, "x"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := e.b.Provision(spec("fail"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Dir(), "fail-run"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(context.Background()); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("run error must carry the runtime's output: %v", err)
	}
	_ = c.Remove(context.Background())
	// Create removes the bundle after a failed start.
	e.b.cfg.Runtime = filepath.Join(t.TempDir(), "missing-runtime")
	if _, err := e.b.Create(context.Background(), spec("gone")); err == nil {
		t.Fatal("missing runtime must fail")
	}
	if left, _ := filepath.Glob(filepath.Join(e.tmp, "t-oci-*")); len(left) != 0 {
		t.Fatalf("failed create left bundles: %v", left)
	}
}

func TestRunStateDirErrors(t *testing.T) {
	e := newEnv(t)
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.b.run(context.Background(), filepath.Join(file, "state"), "/b", "id"); err == nil {
		t.Fatal("state dir under a file must fail")
	}
	ro := t.TempDir()
	if err := os.Mkdir(filepath.Join(ro, "run.err"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := e.b.run(context.Background(), ro, "/b", "id"); err == nil {
		t.Fatal("unwritable run log must fail")
	}
}

func TestWaitAndStop(t *testing.T) {
	e := newEnv(t)
	sb, err := e.b.Create(context.Background(), spec("w"))
	if err != nil {
		t.Fatal(err)
	}
	c := sb.(*Container)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	if _, err := sb.Wait(ctx); err == nil {
		t.Fatal("wait on a running container must block")
	}
	cancel()
	pr, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"sleep", "30"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Dir(), "stubborn"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(context.Background(), 50*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if st, _ := pr.Wait(context.Background()); st.Code == 0 {
		t.Fatalf("exec'd process survived stop: %v", st)
	}
	calls := e.calls(t)
	if !strings.Contains(calls, "kill --all t-w 15") || !strings.Contains(calls, "kill --all t-w 9") {
		t.Fatalf("stop must escalate: %s", calls)
	}
	if st, err := sb.Wait(context.Background()); err != nil || st.Code != -1 {
		t.Fatalf("wait after stop: %v %v", st, err)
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
	if st, err := sb.Wait(context.Background()); err != nil || st.Code != -1 {
		t.Fatalf("wait after remove: %v %v", st, err)
	}
}

func TestStopUnstartedAndPolite(t *testing.T) {
	e := newEnv(t)
	c, err := e.b.Provision(spec("u"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Stop(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.calls(t), "kill") {
		t.Fatal("unstarted container must not be killed")
	}
	_ = c.Remove(context.Background())
	sb, err := e.b.Create(context.Background(), spec("p"))
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.Stop(context.Background(), time.Second); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(e.calls(t), "t-p 9") {
		t.Fatal("container that obeyed SIGTERM must not get SIGKILL")
	}
	_ = sb.Remove(context.Background())
}
