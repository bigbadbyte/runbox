package docker

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

// Live test against a real Docker daemon, opt-in: SANDBOX_DOCKER_LIVE=1,
// SANDBOX_DOCKER_LIVE_IMAGE (needs sh; default busybox:1), and
// SANDBOX_DOCKER_LIVE_RUNTIME (default runc). Run it only against a
// disposable daemon (scripts/test-docker-live.sh starts one inside a
// sysbox container); the driver touches only its own labelled containers,
// but a test daemon keeps a failed run's leftovers off the host.
func TestLiveContract(t *testing.T) {
	if os.Getenv("SANDBOX_DOCKER_LIVE") != "1" {
		t.Skip("set SANDBOX_DOCKER_LIVE=1 (scripts/test-docker-live.sh)")
	}
	d, err := New()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	newBackend := func(t *testing.T, dir string) sandbox.Backend {
		b, err := engine.New(engine.Config{
			Name: "live", Runtime: envOr("SANDBOX_DOCKER_LIVE_RUNTIME", "runc"),
			Options: engine.Options{Engine: d, Image: envOr("SANDBOX_DOCKER_LIVE_IMAGE", "busybox:1"), Prefix: "sandbox-live-", StateDir: dir},
		})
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
	var dir string
	sandboxtest.Contract(t, sandboxtest.Harness{
		New: func(t *testing.T) sandbox.Backend {
			dir = t.TempDir()
			return newBackend(t, dir)
		},
		Restart: func(t *testing.T, _ sandbox.Backend) sandbox.Backend { return newBackend(t, dir) },
	})
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
