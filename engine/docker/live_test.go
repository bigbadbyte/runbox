package docker

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/backends/sysbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// LivePrefix names every container the live tests make, so a cleanup can
// find a killed run's leftovers (scripts/test-docker-live.sh).
const LivePrefix = "sandbox-live-"

// liveBackend: live tests against a real Docker daemon, opt-in:
// SANDBOX_DOCKER_LIVE=1, SANDBOX_DOCKER_LIVE_IMAGE (needs sh; default
// busybox:1) and SANDBOX_DOCKER_LIVE_BACKEND ("" = runtime runc, "sysbox").
// Run via scripts/test-docker-live.sh; the driver touches only its own
// labelled containers.
func liveBackend(t *testing.T, dir string) *engine.Backend {
	t.Helper()
	if os.Getenv("SANDBOX_DOCKER_LIVE") != "1" {
		t.Skip("set SANDBOX_DOCKER_LIVE=1 (scripts/test-docker-live.sh)")
	}
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	o := engine.Options{Engine: d, Image: envOr("SANDBOX_DOCKER_LIVE_IMAGE", "busybox:1"), Prefix: LivePrefix, StateDir: dir}
	var b *engine.Backend
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") == "sysbox" {
		b, err = sysbox.New(o)
	} else {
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
	for _, want := range []string{"NoNewPrivs:\t1", "Seccomp:\t2", "\n64\n", "67108864", "\nlo\n", "init"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Contains(out, "eth0") {
		t.Error("network none, but the sandbox has eth0")
	}
	if os.Getenv("SANDBOX_DOCKER_LIVE_BACKEND") == "sysbox" && strings.Contains(out, "         0          0") {
		t.Error("sysbox: root inside is root on the host (no user namespace)")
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
