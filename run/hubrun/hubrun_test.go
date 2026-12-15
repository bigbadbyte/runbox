package hubrun

import (
	"context"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/sandboxtest"
	"github.com/bigbadbyte/runbox/spec"
)

// agentHandler plays the in-box agent binary: it runs the real agent
// code against the host's shell (sandboxtest.Fake gives no isolation).
func agentHandler(t *testing.T) sandboxtest.Handler {
	return func(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		in, req, err := agent.ReadInput(p.Stdin)
		if err != nil {
			return sandbox.ExitStatus{Code: agent.ExitBadInput}, nil
		}
		cfg := agent.Config{Host: agent.OSHost{TempDir: t.TempDir()}, Sink: agent.NewJSONSink(p.Stdout), Workdir: in.Workdir,
			BaseEnv: map[string]string{"PATH": os.Getenv("PATH")}, Secrets: in.Secrets}
		res := agent.Run(ctx, cfg, req)
		return sandbox.ExitStatus{Code: agent.ExitCode(res.Conclusion)}, nil
	}
}

func newHub(t *testing.T, h sandboxtest.Handler) *hub.Hub {
	return newHubWith(t, h, nil)
}

// newHubWith is newHub with prepare as the "ci" profile's Prepare hook and
// a host volume "data" (/srv/data).
func newHubWith(t *testing.T, h sandboxtest.Handler, prepare func(context.Context, hub.Resolved, *sandbox.Spec) error) *hub.Hub {
	t.Helper()
	b := &sandboxtest.Backend{BackendName: "fake", Handler: h}
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hub.New(hub.Config{
		Registry: reg,
		Profiles: map[string]hub.Profile{"ci": {Backends: []string{"fake"}, Mode: hub.ModeExec, Max: time.Hour, Prepare: prepare,
			Volumes:     map[string]hub.HostVolume{"data": {Path: "/srv/data"}},
			Overridable: hub.Overrides{Fields: map[string]hub.Bound{"resources.cpus": {Max: "4"}, "image": {Allow: []string{"pg:16"}}}}}},
		Clients: map[string]hub.Client{"cli": {Owner: "runbox-test", Profiles: []string{"ci"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hb.Close)
	return hb
}

const workflow = `on: push
jobs:
  gen:
    runs-on: x
    outputs: {v: "${{ steps.s.outputs.v }}"}
    steps:
      - id: s
        shell: sh
        run: echo "v=${{ matrix.n }}" >> "$GITHUB_OUTPUT"
    strategy: {matrix: {n: [1, 2]}}
  use:
    runs-on: x
    needs: gen
    steps:
      - shell: sh
        run: test "${{ needs.gen.outputs.v }}" = 2 && echo "seen ${{ secrets.T }}"
`

func runAll(t *testing.T, hb Sandboxes, src string, events func(string, agent.Event)) *exec.Report {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	r := New(Config{Hub: hb, Client: "cli", Profile: "ci", Agent: "/runbox/agent", Prefix: "t", File: "w.yml", Source: []byte(src),
		Secrets: map[string]string{"T": "sekrit"}, Workdir: t.TempDir(), Events: events})
	return exec.Run(context.Background(), p, exec.Config{Runner: r})
}

func TestEndToEnd(t *testing.T) {
	hb := newHub(t, agentHandler(t))
	var mu sync.Mutex
	var logs []string
	rep := runAll(t, hb, workflow, func(inst string, e agent.Event) {
		if e.Type == agent.EvLog {
			mu.Lock()
			logs = append(logs, inst+": "+e.Text)
			mu.Unlock()
		}
	})
	if rep.Result != exec.Success {
		for _, j := range rep.Jobs {
			t.Logf("%s %s %v %+v", j.ID, j.Result, j.Err, j.Instances)
		}
		t.Fatal(rep.Result)
	}
	if strings.Join(logs, "|") != "use: seen ***" {
		t.Fatalf("logs %q", logs)
	}
	if list, _ := hb.List(context.Background(), "cli"); len(list) != 0 {
		t.Fatalf("sandboxes left: %+v", list)
	}
}

func TestNoNativeInput(t *testing.T) {
	var got []bool
	var mu sync.Mutex
	hb := newHub(t, func(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		in, _, err := agent.ReadInput(p.Stdin)
		mu.Lock()
		got = append(got, err == nil && in.NoNative && strings.Join(p.Env, " ") == "HOME=/root PATH=/p RUNBOX_NODE=/n")
		mu.Unlock()
		return sandbox.ExitStatus{}, nil
	})
	src := "on: push\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n"
	w, _ := spec.Parse("w.yml", []byte(src))
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	r := New(Config{Hub: hb, Client: "cli", Profile: "ci", Agent: "/a", Prefix: "t", File: "w.yml", Source: []byte(src),
		Workdir: t.TempDir(), NoNative: true, AgentEnv: map[string]string{"RUNBOX_NODE": "/n", "PATH": "/p"}})
	exec.Run(context.Background(), p, exec.Config{Runner: r})
	if len(got) != 1 || !got[0] {
		t.Fatal(got)
	}
}

const svcWorkflow = `on: push
jobs:
  a:
    runs-on: x
    services:
      db: {image: "pg:16", ports: ["5432"], options: "--health-cmd ready --health-interval 1ms"}
    steps:
      - shell: sh
        run: echo "port ${{ job.services.db.ports['5432'] }}"
`

// RFC 008 slice 4 on sandboxtest: the service joins the job's network,
// gets healthy, the steps see job.services, and nothing is left behind.
func TestEndToEndServices(t *testing.T) {
	agentRun := agentHandler(t)
	var mu sync.Mutex
	var probes []string
	hb := newHub(t, func(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		if len(p.Args) == 3 && p.Args[0] == "sh" {
			mu.Lock()
			probes = append(probes, p.Args[2])
			mu.Unlock()
			return sandbox.ExitStatus{}, nil
		}
		return agentRun(ctx, p)
	})
	var logs []string
	rep := runAll(t, hb, svcWorkflow, func(_ string, e agent.Event) {
		if e.Type == agent.EvLog {
			mu.Lock()
			logs = append(logs, e.Text)
			mu.Unlock()
		}
	})
	if rep.Result != exec.Success || strings.Join(logs, "|") != "port 5432" || strings.Join(probes, "|") != "ready" {
		t.Fatalf("%s %+v logs %q probes %q", rep.Result, rep.Jobs[0].Instances, logs, probes)
	}
	if list, _ := hb.List(context.Background(), "cli"); len(list) != 0 {
		t.Fatalf("sandboxes left: %+v", list)
	}
}

// A service the profile doesn't allow fails the job; the job box goes too.
func TestEndToEndServiceRefused(t *testing.T) {
	hb := newHub(t, agentHandler(t))
	rep := runAll(t, hb, strings.Replace(svcWorkflow, "pg:16", "pg:17", 1), nil)
	if rep.Result != exec.Failure || !strings.Contains(rep.Jobs[0].Instances[0].Err.Error(), "service db") {
		t.Fatalf("%+v", rep.Jobs[0].Instances)
	}
	if list, _ := hb.List(context.Background(), "cli"); len(list) != 0 {
		t.Fatalf("sandboxes left: %+v", list)
	}
}

// Q42 on the real hub: a runbox volume reaches the job box as a bind mount
// of the profile's host directory; an unknown name fails the job.
func TestEndToEndVolumes(t *testing.T) {
	var mu sync.Mutex
	var mounts []sandbox.Mount
	hb := newHubWith(t, agentHandler(t), func(_ context.Context, _ hub.Resolved, s *sandbox.Spec) error {
		mu.Lock()
		mounts = append(mounts, s.Mounts...)
		mu.Unlock()
		return nil
	})
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    volumes: [{name: data, path: /data, readOnly: true}]\n    steps: [{shell: sh, run: 'true'}]\n"
	if rep := runAll(t, hb, src, nil); rep.Result != exec.Success {
		t.Fatalf("%+v", rep.Jobs[0].Instances)
	}
	if !slices.Equal(mounts, []sandbox.Mount{{Source: "/srv/data", Target: "/data", ReadOnly: true}}) {
		t.Fatalf("mounts %+v", mounts)
	}
	rep := runAll(t, hb, strings.Replace(src, "name: data", "name: nope", 1), nil)
	if rep.Result != exec.Failure || !strings.Contains(rep.Jobs[0].Instances[0].Err.Error(), `"nope" is not a volume`) {
		t.Fatalf("%+v", rep.Jobs[0].Instances)
	}
}

// RFC 010 slice 2 on the real hub: container.credentials from secrets reach
// the backend spec's image credentials.
func TestEndToEndCredentials(t *testing.T) {
	var mu sync.Mutex
	var auths []sandbox.RegistryAuth
	hb := newHubWith(t, agentHandler(t), func(_ context.Context, _ hub.Resolved, s *sandbox.Spec) error {
		mu.Lock()
		auths = append(auths, s.ImageAuth)
		mu.Unlock()
		return nil
	})
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    container: {image: 'pg:16', credentials: {username: u, password: '${{ secrets.T }}'}}\n" +
		"    steps: [{shell: sh, run: 'true'}]\n"
	if rep := runAll(t, hb, src, nil); rep.Result != exec.Success {
		t.Fatalf("%+v", rep.Jobs[0].Instances)
	}
	if !slices.Equal(auths, []sandbox.RegistryAuth{{Username: "u", Password: "sekrit"}}) {
		t.Fatalf("auths %v", auths)
	}
}

// The agent gets no PATH of the runner's: the box keeps its image's.
func TestAgentEnvKeepsImagePath(t *testing.T) {
	r := New(Config{AgentEnv: map[string]string{"RUNBOX_NODE": "/n"}})
	if got := strings.Join(r.agentEnv(), " "); got != "HOME=/root RUNBOX_NODE=/n" {
		t.Fatal(got)
	}
}
