package app

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	sandbox "github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	runboxdrv "github.com/bigbadbyte/runbox/adapters/ci/driver/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/scaler"
	"github.com/bigbadbyte/runbox/cli"
	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/server"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/hub"
)

// Live runbox names: runner containers are sandbox-live-rb-live.gha.<runner>
// on the throwaway network sandbox-live-rb (scripts/test-runbox-live.sh
// makes and removes both).
const (
	rbOwner   = "rb-live"
	rbNetwork = "sandbox-live-rb"
	rbLabel   = "rb-live"
)

const rbHello = `on: workflow_dispatch
jobs:
  hello:
    runs-on: rb-live
    steps:
      - run: echo "in box uid=$(id -u)"
      - run: test -x /usr/local/bin/runbox && echo box-ok
`

const rbSleep = `on: workflow_dispatch
jobs:
  sleepy:
    runs-on: rb-live
    steps:
      - run: echo sleeping && sleep 600
`

const rbLate = `on: workflow_dispatch
jobs:
  late:
    runs-on: rb-live
    timeout-minutes: 0.05
    steps:
      - run: sleep 600
`

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

// TestLiveRunboxEndToEnd is RFC 005's end-to-end acceptance: a runbox
// server, and the host daemon's loop (driver runbox, scaler, hub, sysbox)
// running its queued runs in single-use sandboxes. A submitted workflow
// succeeds and `runbox logs -f` streams it; cancelling a running run stops
// its sandbox.
func TestLiveRunboxEndToEnd(t *testing.T) {
	bin := os.Getenv("SANDBOX_RUNBOX_LIVE_BIN")
	if bin == "" {
		t.Skip("set SANDBOX_RUNBOX_LIVE_BIN (scripts/test-runbox-live.sh)")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	url := rbServer(ctx, t)
	c, err := config.Parse([]byte("driver: runbox\nurl: " + url + "\nname: " + rbLabel + "\ntoken: pool\nmaxRunners: 1\n" +
		"runner: {image: \"ubuntu:noble\", network: " + rbNetwork + ", resources: {max: {cpus: 1, memoryMB: 1024, pids: 1024}}}\n"))
	if err != nil {
		t.Fatal(err)
	}
	rh := RunnerHost{Init: runboxdrv.Init, Volumes: StartVolumes{Mounts: []sandbox.Mount{
		{Source: bin, Target: "/usr/local/bin/runbox", ReadOnly: true}}}}
	h := liveHub(ctx, t, c, rh, rbOwner)
	rbDaemon(ctx, t, c, h)
	t.Setenv(cli.EnvServer, url)
	t.Setenv(cli.EnvToken, "user")
	user := &client.Client{Base: url, Token: "user"}
	id := rbSubmit(ctx, t, user, rbHello)
	if out, code := rbLogs(ctx, id); code != cli.ExitOK || !strings.Contains(out, "box-ok") {
		t.Fatalf("logs -f: exit %d\n%s", code, out)
	}
	if r, _ := user.Run(ctx, id); r.State != string(store.Succeeded) {
		t.Fatalf("run %s: %s", id, r.State)
	}
	rbWaitSandboxes(ctx, t, h, 0)
	rbCancel(ctx, t, h, user)
	rbTimeout(ctx, t, h, user)
}

// rbTimeout submits a job that runs past its timeout-minutes (3 s): the
// run ends timed-out and its sandbox goes.
func rbTimeout(ctx context.Context, t *testing.T, h *hub.Hub, user *client.Client) {
	t.Helper()
	id := rbSubmit(ctx, t, user, rbLate)
	start := time.Now()
	for r, _ := user.Run(ctx, id); !store.State(r.State).Final(); r, _ = user.Run(ctx, id) {
		if ctx.Err() != nil {
			t.Fatalf("run %s never ended: %s", id, r.State)
		}
		time.Sleep(time.Second)
	}
	if r, _ := user.Run(ctx, id); r.State != string(store.TimedOut) {
		t.Fatalf("run %s: %s", id, r.State)
	}
	rbWaitSandboxes(ctx, t, h, 0)
	t.Logf("timed-out run ended and its sandbox gone after %s", time.Since(start).Round(time.Second))
}

// rbCancel submits a long run, waits until it runs in a sandbox, cancels
// it and expects the sandbox gone.
func rbCancel(ctx context.Context, t *testing.T, h *hub.Hub, user *client.Client) {
	t.Helper()
	id := rbSubmit(ctx, t, user, rbSleep)
	for r, _ := user.Run(ctx, id); r.State != string(store.Running); r, _ = user.Run(ctx, id) {
		if ctx.Err() != nil {
			t.Fatalf("run %s never ran: %s", id, r.State)
		}
		time.Sleep(time.Second)
	}
	rbWaitSandboxes(ctx, t, h, 1)
	if _, err := user.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	rbWaitSandboxes(ctx, t, h, 0)
	t.Logf("cancelled run's sandbox gone after %s", time.Since(start).Round(time.Second))
	if r, _ := user.Run(ctx, id); r.State != string(store.Cancelled) {
		t.Fatalf("run %s: %s", id, r.State)
	}
}

// rbServer serves a runbox control plane on this container's address
// (the runners reach it over rbNetwork): token "user" submits and reads,
// token "pool" is the daemon's (pools:run).
func rbServer(ctx context.Context, t *testing.T) string {
	t.Helper()
	ip := rbAddr(t)
	ln, err := net.Listen("tcp", net.JoinHostPort(ip, "0"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := server.Config{Store: store.NewMemory(), Queue: sched.New(wallClock{}, time.Minute), Auth: api.Tokens{
		api.HashToken("user"): {Name: "me", Scopes: []api.Scope{api.ScopeRead, api.ScopeWrite}},
		api.HashToken("pool"): {Name: "daemon", Scopes: []api.Scope{api.ScopePool}},
	}}
	sctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = server.Serve(sctx, ln, cfg) }()
	t.Cleanup(func() { stop(); <-done })
	url := "http://" + ln.Addr().String()
	for ctx.Err() == nil {
		if resp, err := http.Get(url + "/api/v1/openapi.json"); err == nil {
			resp.Body.Close()
			return url
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("server did not come up")
	return ""
}

// rbAddr is this container's IPv4 address (not loopback).
func rbAddr(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && n.IP.To4() != nil {
			return n.IP.String()
		}
	}
	t.Fatal("no IPv4 address")
	return ""
}

// rbDaemon runs the daemon loop for c's profile: the runbox driver's pool
// (polled every 500ms) and the scaler on h.
func rbDaemon(ctx context.Context, t *testing.T, c *config.Config, h *hub.Hub) {
	t.Helper()
	drv, err := ci.Get(c.Driver)
	if err != nil {
		t.Fatal(err)
	}
	p, err := drv.Open(ctx, ci.PoolSpec{Profile: config.DefaultProfile, Name: c.Name, Labels: c.AllLabels(), MaxRunners: c.MaxRunners,
		URL: c.URL, Credentials: ci.Credentials{Token: c.DriverValues["token"]}})
	if err != nil {
		t.Fatal(err)
	}
	pool := p.(*runboxdrv.Pool)
	pool.Poll = 500 * time.Millisecond
	sc, err := scaler.New(ScalerOptions(config.DefaultProfile, c, drv.Image().Contract, "", slog.Default()), pool, h)
	if err != nil {
		t.Fatal(err)
	}
	dctx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = Run(dctx, pool, sc, slog.Default(), nil) }()
	t.Cleanup(func() { stop(); <-done })
}

func rbSubmit(ctx context.Context, t *testing.T, user *client.Client, wf string) string {
	t.Helper()
	r, err := user.Submit(ctx, api.SubmitRequest{Workflow: "live", Source: wf})
	if err != nil {
		t.Fatal(err)
	}
	return r.ID
}

// rbLogs is `runbox logs -f <id>`: its output and exit code.
func rbLogs(ctx context.Context, id string) (string, int) {
	var out bytes.Buffer
	w := io.MultiWriter(&out, os.Stderr)
	code := cli.Root().Run(ctx, []string{"logs", "-f", id}, cli.IO{Stdout: w, Stderr: w})
	return out.String(), code
}

// rbWaitSandboxes waits until h has n sandboxes.
func rbWaitSandboxes(ctx context.Context, t *testing.T, h *hub.Hub, n int) {
	t.Helper()
	for {
		infos, err := h.List(ctx, Client)
		if err == nil && len(infos) == n {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("hub has %d sandboxes, want %d (%v)", len(infos), n, err)
		case <-time.After(time.Second):
		}
	}
}
