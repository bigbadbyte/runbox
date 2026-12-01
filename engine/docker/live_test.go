package docker

import (
	"bytes"
	"context"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/confined"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/gvisor"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/sysbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// LivePrefix names every container the live tests make, so a cleanup can
// find a killed run's leftovers (scripts/test-docker-live.sh).
const LivePrefix = "sandbox-live-"

// liveBackend: live tests against a real Docker daemon, opt-in:
// SANDBOX_DOCKER_LIVE=1, SANDBOX_DOCKER_LIVE_IMAGE (needs sh; default
// busybox:1) and SANDBOX_DOCKER_LIVE_BACKEND ("" = runtime runc, "sysbox",
// "gvisor").
// Run via scripts/test-docker-live.sh; the driver touches only its own
// labelled containers.
func liveBackend(t *testing.T, dir string) *engine.Backend {
	t.Helper()
	return liveBackendImage(t, dir, envOr("SANDBOX_DOCKER_LIVE_IMAGE", "busybox:1"))
}

func liveBackendImage(t *testing.T, dir, image string) *engine.Backend {
	t.Helper()
	return liveBackendWith(t, engine.Options{Image: image, StateDir: dir})
}

// liveBackendKeep is liveBackend with kept state named by keepPrefix.
func liveBackendKeep(t *testing.T, dir, keepPrefix string) *engine.Backend {
	t.Helper()
	return liveBackendWith(t, engine.Options{Image: envOr("SANDBOX_DOCKER_LIVE_IMAGE", "busybox:1"), StateDir: dir, KeepPrefix: keepPrefix})
}

func liveBackendWith(t *testing.T, o engine.Options) *engine.Backend {
	t.Helper()
	if os.Getenv("SANDBOX_DOCKER_LIVE") != "1" {
		t.Skip("set SANDBOX_DOCKER_LIVE=1 (scripts/test-docker-live.sh)")
	}
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	o.Engine, o.Prefix = d, LivePrefix
	var b *engine.Backend
	switch os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") {
	case "sysbox":
		b, err = sysbox.New(o)
	case "gvisor":
		b, err = gvisor.New(o)
	case "confined":
		b, err = confined.New(o)
	default:
		b, err = engine.New(engine.Config{Name: "live", Runtime: "runc", Options: o})
	}
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := b.Preflight(ctx); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestLiveContract(t *testing.T) {
	var dir string
	sandboxtest.Contract(t, sandboxtest.Harness{
		New: func(t *testing.T) sandbox.Backend {
			dir = t.TempDir()
			return liveBackend(t, dir)
		},
		Restart: func(t *testing.T, _ sandbox.Backend) sandbox.Backend { return liveBackend(t, dir) },
	})
}

// The settings the adapter applies hold inside a real container: no new
// privileges, a seccomp filter, limits, the init process, no network.
// gVisor's kernel shows neither the seccomp filter (it sits on the host-side
// sentry) nor the cgroup files (the limits sit on the sandbox's host cgroup),
// so for gvisor those are read from the engine instead.
func TestLiveConfinement(t *testing.T) {
	b := liveBackend(t, t.TempDir())
	ctx := context.Background()
	sb, err := b.Create(ctx, sandbox.Spec{Owner: "live", Name: "confine", Limits: sandbox.Limits{Pids: 64, MemoryBytes: 64 << 20}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	out := liveRun(t, sb, "grep -E '^(NoNewPrivs|Seccomp):' /proc/self/status; cat /sys/fs/cgroup/pids.max /sys/fs/cgroup/memory.max;"+
		" tail -n +3 /proc/net/dev | cut -d: -f1 | tr -d ' '; cat /proc/1/comm; cat /proc/self/uid_map")
	t.Logf("inside:\n%s", out)
	want := []string{"NoNewPrivs:\t1", "\nlo\n", "init"}
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") == "gvisor" {
		liveEngineLimits(t, sb.ID(), 64, 64<<20)
	} else {
		want = append(want, "Seccomp:\t2", "\n64\n", "67108864")
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			t.Errorf("missing %q", w)
		}
	}
	if strings.Contains(out, "eth0") {
		t.Error("network none, but the sandbox has eth0")
	}
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") == "sysbox" && strings.Contains(out, "         0          0") {
		t.Error("sysbox: root inside is root on the host (no user namespace)")
	}
}

// liveEngineLimits checks the limits and the no-new-privileges option the
// daemon recorded for the sandbox's container.
func liveEngineLimits(t *testing.T, id string, pids, mem int64) {
	t.Helper()
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ci, err := d.c.ContainerInspect(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	hc := ci.HostConfig
	if hc.PidsLimit == nil || *hc.PidsLimit != pids || hc.Memory != mem || hc.Runtime != gvisor.Runtime {
		t.Errorf("engine limits: runtime %q pids %v memory %d", hc.Runtime, hc.PidsLimit, hc.Memory)
	}
	if len(hc.SecurityOpt) == 0 || hc.SecurityOpt[0] != "no-new-privileges:true" {
		t.Errorf("security opts %v", hc.SecurityOpt)
	}
}

func liveRun(t *testing.T, sb sandbox.Sandbox, script string) string {
	t.Helper()
	var out, errb bytes.Buffer
	p, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"sh", "-c", script}, Stdout: &out, Stderr: &errb})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(context.Background()); err != nil || st.Code != 0 {
		t.Fatalf("%+v %v: %s", st, err, errb.String())
	}
	return out.String()
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// gVisor: the workload talks to gVisor's own kernel, not the host's.
func TestLiveGVisorKernel(t *testing.T) {
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") != "gvisor" {
		t.Skip("SANDBOX_DOCKER_LIVE_BACKEND=gvisor only")
	}
	b := liveBackend(t, t.TempDir())
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "live", Name: "kernel"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	out := liveRun(t, sb, "dmesg | head -1; uname -r")
	t.Logf("inside:\n%s", out)
	if !strings.Contains(out, "Starting gVisor") || !strings.Contains(out, "gvisor") {
		t.Errorf("not running on gVisor's kernel:\n%s", out)
	}
}

// gVisor: a syscall its kernel does not implement (fanotify_init) fails with
// ENOSYS, where runc's seccomp profile answers EPERM. The static test binary
// is piped into the sandbox and run as the probe.
func TestLiveGVisorENOSYS(t *testing.T) {
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") != "gvisor" || runtime.GOARCH != "amd64" {
		t.Skip("SANDBOX_DOCKER_LIVE_BACKEND=gvisor on amd64 only")
	}
	b := liveBackend(t, t.TempDir())
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "live", Name: "enosys"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	out := liveRunProbe(t, sb, "SANDBOX_SYSCALL_PROBE=1 /tmp/probe -test.run '^TestSyscallProbe$' -test.v")
	if !strings.Contains(out, "errno=38") {
		t.Errorf("fanotify_init did not fail with ENOSYS:\n%s", out)
	}
}

// liveRunProbe copies this (static) test binary to /tmp/probe in the sandbox
// over stdin, then runs script.
func liveRunProbe(t *testing.T, sb sandbox.Sandbox, script string) string {
	t.Helper()
	self, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer self.Close()
	var out, errb bytes.Buffer
	p, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: []string{"sh", "-c",
		"cat > /tmp/probe && chmod 755 /tmp/probe && " + script}, Stdin: self, Stdout: &out, Stderr: &errb})
	if err != nil {
		t.Fatal(err)
	}
	if st, err := p.Wait(context.Background()); err != nil || st.Code != 0 {
		t.Fatalf("%+v %v: %s %s", st, err, out.String(), errb.String())
	}
	return out.String()
}

// sysbox: an inner dockerd runs a container without privilege (the image is
// built from the probe binary, no pull), and /proc shows the sandbox's own
// uptime, not the host's. SANDBOX_DOCKER_LIVE_NESTED_IMAGE has dockerd.
func TestLiveSysboxNestedDocker(t *testing.T) {
	img := os.Getenv("SANDBOX_DOCKER_LIVE_NESTED_IMAGE")
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") != "sysbox" || img == "" {
		t.Skip("SANDBOX_DOCKER_LIVE_BACKEND=sysbox with SANDBOX_DOCKER_LIVE_NESTED_IMAGE only")
	}
	b := liveBackendImage(t, t.TempDir(), img)
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "live", Name: "nested"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	out := liveRunProbe(t, sb, `(dockerd >/tmp/d.log 2>&1 &); for i in $(seq 60); do docker info >/dev/null 2>&1 && break; sleep 1; done
mkdir /tmp/img && cp /tmp/probe /tmp/img/ && tar -C /tmp/img -c probe | docker import - local/probe >/dev/null
docker run --rm --network none -e SANDBOX_SYSCALL_PROBE=1 local/probe /probe -test.run '^TestSyscallProbe$' | grep -q '^PASS' && echo inner-ok
echo "uptime $(cut -d' ' -f1 /proc/uptime)"`)
	t.Logf("inside:\n%s", out)
	if !strings.Contains(out, "inner-ok") {
		t.Error("inner docker run failed")
	}
	// A fresh sandbox's own uptime; the host's would be the daemon host's
	// (weeks here). Fails only right after a host boot.
	if up := liveUptime(out); up <= 0 || up > 3600 {
		t.Errorf("/proc/uptime %v is not the sandbox's own", up)
	}
}

// confined (inside the test's private dockerd only): an inner dockerd
// starts, nested namespaces work, the dropped capabilities are gone and no
// host block device is reachable.
func TestLiveConfinedNested(t *testing.T) {
	img := os.Getenv("SANDBOX_DOCKER_LIVE_NESTED_IMAGE")
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") != "confined" || img == "" {
		t.Skip("scripts/test-docker-live.sh confined only")
	}
	b := liveBackendImage(t, t.TempDir(), img)
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "live", Name: "confined"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	out := liveRun(t, sb, `(dockerd >/tmp/d.log 2>&1 &); for i in $(seq 60); do docker info >/dev/null 2>&1 && break; sleep 1; done
docker info >/dev/null 2>&1 && echo dockerd-ok || tail -5 /tmp/d.log
unshare -m -p -f --mount-proc true && echo nested-ok
grep CapEff /proc/self/status
mknod /tmp/sda b 8 0 2>/dev/null && head -c1 /tmp/sda >/dev/null 2>&1 && echo blockdev-open
awk '$5=="/var/lib/docker"{f=1} END{if(f)print "docker-volume"}' /proc/self/mountinfo`)
	t.Logf("inside:\n%s", out)
	for _, want := range []string{"dockerd-ok", "nested-ok", "docker-volume"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(out, "blockdev-open") {
		t.Error("a host block device is readable")
	}
	_, capEff, _ := strings.Cut(out, "CapEff:")
	if c, err := strconv.ParseUint(strings.TrimSpace(strings.SplitN(capEff, "\n", 2)[0]), 16, 64); err != nil || c&(1<<16|1<<17|1<<22) != 0 {
		t.Errorf("CapEff %q: SYS_MODULE, SYS_RAWIO or SYS_BOOT kept (%v)", capEff, err)
	}
}

func liveUptime(out string) float64 {
	_, v, _ := strings.Cut(out, "uptime ")
	f, _ := strconv.ParseFloat(strings.TrimSpace(v), 64)
	return f
}

// TestSyscallProbe is the probe the live tests run inside a sandbox.
func TestSyscallProbe(t *testing.T) {
	if os.Getenv("SANDBOX_SYSCALL_PROBE") != "1" {
		t.Skip("run inside a sandbox by TestLiveGVisorENOSYS")
	}
	_, _, e := syscall.RawSyscall(300, 0, 0, 0) // fanotify_init on amd64
	t.Logf("errno=%d %v", int(e), e)
}
