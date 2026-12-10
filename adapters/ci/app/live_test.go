package app

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/scaler"
	"github.com/bigbadbyte/runbox/backends/sysbox"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/engine/docker"
	"github.com/bigbadbyte/runbox/hub"
)

// Live names: containers are sandbox-live-gha-live.gha.<runner>, so the
// cleanup in scripts/test-gha-adapter-live.sh finds them and nothing else.
const (
	livePrefix = "sandbox-live-"
	liveOwner  = "gha-live"
)

// recPool is a CI pool that hands out fake JIT configs and records revokes.
type recPool struct{ revoked chan string }

func (recPool) Accept(context.Context, []string) error { return nil }
func (recPool) Register(_ context.Context, n string) (ci.Registration, error) {
	return ci.Registration{ID: "id-" + n, Env: map[string]string{"ACTIONS_RUNNER_INPUT_JITCONFIG": "bm90LWEtcmVhbC1qaXQ="}}, nil
}
func (p recPool) Revoke(_ context.Context, id string) error { p.revoked <- id; return nil }

// TestLiveRunnerLifecycle runs one runner from the real runner image under
// sysbox on the host daemon, through the hub and the scaler. Its JIT config
// is fake, so the runner fails to register and exits; that must happen
// after the image's private dockerd came up (exit code not 64 = no JIT, not
// 70 = dockerd failed). The hub then removes the container and the scaler
// revokes the never-busy registration.
func TestLiveRunnerLifecycle(t *testing.T) {
	if os.Getenv("SANDBOX_GHA_LIVE") != "1" {
		t.Skip("set SANDBOX_GHA_LIVE=1 (scripts/test-gha-adapter-live.sh)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	c, err := config.Parse([]byte("url: https://github.com/acme\nname: live\ntoken: t\nmaxRunners: 1\n" +
		"runner: {resources: {max: {cpus: 2, memoryMB: 2048, pids: 4096}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	h := liveHub(ctx, t, c, RunnerHost{}, liveOwner)
	events, err := h.Events(ctx, Client)
	if err != nil {
		t.Fatal(err)
	}
	pool := recPool{revoked: make(chan string, 4)}
	sc, err := scaler.New(ScalerOptions(config.DefaultProfile, c, "github/v1", "", slog.Default()), pool, h)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sc.Shutdown(context.Background(), true) })
	if err := sc.Watch(ctx); err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	if err := sc.HandleEvent(ctx, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	if len(sc.Runners()) != 1 {
		t.Fatalf("runner not started: %v", sc.Runners())
	}
	sc.SetOnline(false) // no replacement once it exits
	ev := waitExit(ctx, t, events)
	if strings.HasSuffix(ev.Detail, " 64") || strings.HasSuffix(ev.Detail, " 70") {
		t.Fatalf("runner image failed before the runner ran: %s", ev.Detail)
	}
	t.Logf("runner exited: %s", ev.Detail)
	select {
	case id := <-pool.revoked:
		t.Logf("revoked %s", id)
	case <-ctx.Done():
		t.Fatal("never-busy registration not revoked")
	}
	if infos, _ := h.List(ctx, Client); len(infos) != 0 {
		t.Fatalf("hub still has %d sandboxes", len(infos))
	}
}

func liveHub(ctx context.Context, t *testing.T, c *config.Config, rh RunnerHost, owner string) *hub.Hub {
	t.Helper()
	d, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	b, err := sysbox.New(engine.Options{Engine: d, Image: c.Run.Image, Prefix: livePrefix, StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Preflight(ctx); err != nil {
		t.Fatal(err)
	}
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	cfg := hubCfg(c, reg, Runtimes[0], rh)
	cl := cfg.Clients[Client]
	cl.Owner = owner
	cfg.Clients[Client] = cl
	h, err := hub.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.Close)
	h.Start(ctx)
	return h
}

func waitExit(ctx context.Context, t *testing.T, events <-chan hub.Event) hub.Event {
	t.Helper()
	for {
		select {
		case ev := <-events:
			if ev.Kind == hub.EventExited {
				return ev
			}
			t.Logf("hub event %s %s", ev.Kind, ev.Detail)
		case <-ctx.Done():
			t.Fatal("runner did not exit in time")
		}
	}
}
