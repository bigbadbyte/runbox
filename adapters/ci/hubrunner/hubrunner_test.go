package hubrunner

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/cli"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/sandboxtest"
	"github.com/bigbadbyte/runbox/spec"
)

// agentStream is what the fake agent prints: a successful job.
const agentStream = `{"type":"hello","protocol":"agent/v1"}` + "\n" + `{"type":"job-end","conclusion":"success"}` + "\n"

// recorder is a fake engine whose processes print agentStream and record
// their argv and environment.
type recorder struct {
	mu   sync.Mutex
	args [][]string
	env  [][]string
}

func (r *recorder) handle(_ context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
	r.mu.Lock()
	r.args, r.env = append(r.args, p.Args), append(r.env, p.Env)
	r.mu.Unlock()
	io.WriteString(p.Stdout, agentStream) //nolint:errcheck
	return sandbox.ExitStatus{}, nil
}

func testDeps(e engine.Engine, exe string) deps {
	return deps{
		newEngine:  func() (engine.Engine, error) { return e, nil },
		executable: func() (string, error) { return exe, nil },
		mkdir:      func(string, os.FileMode) error { return errors.New("read-only") },
		log:        slog.New(slog.DiscardHandler),
	}
}

// fixture writes a config and an agent binary; it returns the config
// path and the agent's directory (a fake executable lives there).
func fixture(t *testing.T, doc string) (cfgPath, exe string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "runbox-agent"), []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return cfgPath, filepath.Join(dir, "runbox")
}

const twoProfiles = "runner: {image: busybox:1.36, jobImages: [alpine:3]}\naux:\n  big:\n    labels: [big]\n"

const workflow = `on: push
jobs:
  small:
    runs-on: linux
    steps: [{run: echo hi}]
  large:
    runs-on: [big]
    container: alpine:3
    steps: [{run: echo hi}]
`

func runAll(t *testing.T, r exec.Runner) *exec.Report {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(workflow))
	p, err := plan.New(w)
	if ds.HasErrors() || err != nil {
		t.Fatalf("%s %v", ds, err)
	}
	rep := exec.Run(context.Background(), p, exec.Config{Runner: r})
	return rep
}

// A workflow runs through the hub: one sandbox per job, in the profile
// its runs-on labels pick, with the agent mounted and the caller's
// RUNBOX_NODE passed on; the sandboxes go with their jobs.
func TestRunWorkflow(t *testing.T) {
	rec := &recorder{}
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}, Handler: rec.handle}
	cfg, exe := fixture(t, twoProfiles)
	f := &factory{deps: testDeps(e, exe)}
	env := map[string]string{"RUNBOX_NODE": "/usr/bin/node", "HOME": "/x"}
	r, err := f.runner(cli.RunContext{Config: cfg, HostEnv: env, File: "w.yml", Source: []byte(workflow), RunID: "7"})
	if err != nil {
		t.Fatal(err)
	}
	rep := runAll(t, r)
	if rep.Result != exec.Success {
		for _, j := range rep.Jobs {
			t.Logf("%s %s %v", j.ID, j.Result, j.Err)
		}
		t.Fatal(rep.Result)
	}
	checkRuns(t, e.Runs())
	agentEnv := strings.Join(rec.env[0], " ")
	if rec.args[0][0] != AgentPath || !strings.Contains(agentEnv, "RUNBOX_NODE=/usr/bin/node") || strings.Contains(agentEnv, "HOME=/x") {
		t.Fatal(rec.args, rec.env)
	}
	checkBuilt(t, f, cfg, env)
}

// checkRuns: one sysbox sandbox per job, named by run, agent mounted
// read-only, each job in its own image.
func checkRuns(t *testing.T, runs []engine.Container) {
	t.Helper()
	images := map[string]bool{}
	for _, c := range runs {
		images[c.Image] = true
		named := strings.HasPrefix(c.Name, "sandbox-runbox.gha") && strings.Contains(c.Name, ".r7902699b-")
		mounted := len(c.Mounts) > 0 && c.Mounts[0].Target == AgentPath && c.Mounts[0].ReadOnly
		if !named || !mounted || c.Runtime != "sysbox-runc" {
			t.Fatalf("%+v", c)
		}
	}
	if len(runs) != 2 || !images["busybox:1.36"] || !images["alpine:3"] {
		t.Fatal(images)
	}
}

// checkBuilt: no sandbox left, routing by labels, the hub cached.
func checkBuilt(t *testing.T, f *factory, cfg string, env map[string]string) {
	t.Helper()
	b := f.built[firstKey(f)]
	if list, _ := b.hub.List(context.Background(), Client); len(list) != 0 {
		t.Fatalf("left: %+v", list)
	}
	if b.profileFor([]string{"BIG"}) != "gha-big" || b.profileFor([]string{"big", "gpu"}) != "gha" || b.profileFor(nil) != "gha" {
		t.Fatal("routing")
	}
	again, err := f.hub("", cfg, env)
	if err != nil || again != b {
		t.Fatal("not cached", err)
	}
}

func firstKey(f *factory) string {
	for k := range f.built {
		return k
	}
	return ""
}

// An image outside runner.image and runner.jobImages is refused.
func TestImageNotAllowed(t *testing.T) {
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}, Handler: (&recorder{}).handle}
	cfg, exe := fixture(t, "runner: {image: busybox:1.36}\n")
	r, err := (&factory{deps: testDeps(e, exe)}).runner(cli.RunContext{Config: cfg, HostEnv: map[string]string{}, RunID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := spec.Parse("w.yml", []byte("on: push\njobs:\n  a:\n    runs-on: x\n    container: node:22\n    steps: [{run: x}]\n"))
	out := r.RunJob(context.Background(), exec.Instance{Job: w.Jobs[0], Contexts: map[string]any{}})
	if out.Result != exec.Failure || out.Err == nil || !strings.Contains(out.Err.Error(), "not allowed") {
		t.Fatalf("%+v", out)
	}
}

// Setup errors name their cause.
func TestRunnerErrors(t *testing.T) {
	good, exe := fixture(t, "runner: {image: busybox:1.36}\n")
	sysbox := func() engine.Engine { return &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}} }
	bad, _ := fixture(t, "runner: {image: \"\"}\n")
	for _, tc := range []struct {
		name, cfg, want string
		env             map[string]string
		eng             engine.Engine
		engErr          error
		exe             string
	}{
		{"no config", "", "needs -config", nil, sysbox(), nil, exe},
		{"missing file", "/nonexistent/c.yaml", "c.yaml", nil, sysbox(), nil, exe},
		{"invalid", bad, "runner.image", nil, sysbox(), nil, exe},
		{"instance", good, "reserved", map[string]string{EnvInstance: "gha"}, sysbox(), nil, exe},
		{"no agent", good, "RUNBOX_AGENT", nil, sysbox(), nil, "/nonexistent/runbox"},
		{"engine", good, "engine: down", nil, nil, errors.New("down"), exe},
		{"no sysbox", good, "runtime probe", nil, &sandboxtest.Engine{RuntimeList: []string{"runc"}}, nil, exe},
		{"explicit", good, "runc is not available", map[string]string{"GHA_SCALESET_RUNNER_RUNTIME": "runc",
			"GHA_SCALESET_RUNNER_ALLOWEDRUNTIMES": "sysbox-runc,runc"}, sysbox(), nil, exe},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := testDeps(tc.eng, tc.exe)
			if tc.engErr != nil {
				d.newEngine = func() (engine.Engine, error) { return nil, tc.engErr }
			}
			env := tc.env
			if env == nil {
				env = map[string]string{}
			}
			_, err := (&factory{deps: d}).runner(cli.RunContext{Config: tc.cfg, HostEnv: env})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%v, want %q", err, tc.want)
			}
		})
	}
}

// RUNBOX_AGENT names the agent; a named instance prefixes the sandboxes.
func TestAgentAndInstance(t *testing.T) {
	cfg, _ := fixture(t, "runner: {image: busybox:1.36}\n")
	agentPath := filepath.Join(filepath.Dir(cfg), "runbox-agent")
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}, Handler: (&recorder{}).handle}
	d := testDeps(e, "/nonexistent/runbox")
	env := map[string]string{EnvAgent: agentPath, EnvInstance: "rbxtest"}
	r, err := (&factory{deps: d}).runner(cli.RunContext{Config: cfg, HostEnv: env, RunID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := spec.Parse("w.yml", []byte("on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: x}]\n"))
	if out := r.RunJob(context.Background(), exec.Instance{Job: w.Jobs[0], Contexts: map[string]any{}}); out.Result != exec.Success {
		t.Fatalf("%+v", out)
	}
	c := e.Runs()[0]
	if !strings.HasPrefix(c.Name, "rbxtest-runbox.") || c.Network != "rbxtest-ci" || c.Mounts[0].Source != agentPath {
		t.Fatalf("%+v", c)
	}
}

// Extra volumes are offered by name, read-only unless their mode has w.
func TestVolumesOf(t *testing.T) {
	got := volumesOf(config.VolumesConfig{
		"ro": {HostPath: "/srv/ro", MountPath: "/mnt/ro", Mode: "r"},
		"rw": {HostPath: "/srv/rw", MountPath: "/mnt/rw", Mode: "rw"},
	})
	if !got["ro"].ReadOnly || got["rw"].ReadOnly || got["rw"].Path != "/srv/rw" || len(got) != 2 {
		t.Fatal(got)
	}
}

// An untrusted run needs the untrusted preset: on sysbox only, it fails
// naming what is missing and makes no sandbox.
func TestUntrusted(t *testing.T) {
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc", "runsc"}, Handler: (&recorder{}).handle}
	cfg, exe := fixture(t, twoProfiles+"volumes: {data: {hostPath: /srv/d, mountPath: /d}}\n")
	f := &factory{deps: testDeps(e, exe)}
	r, err := f.runner(cli.RunContext{Config: cfg, HostEnv: map[string]string{}, RunID: "1", Untrusted: true})
	if err != nil {
		t.Fatal(err)
	}
	w, _ := spec.Parse("w.yml", []byte("on: push\njobs:\n  a:\n    runs-on: big\n    steps: [{run: x}]\n"))
	out := r.RunJob(context.Background(), exec.Instance{Job: w.Jobs[0], Contexts: map[string]any{}})
	if out.Result != exec.Failure || out.Err == nil || !strings.Contains(out.Err.Error(), "host_kernel_shielded") || len(e.Runs()) != 0 {
		t.Fatalf("%+v %d", out, len(e.Runs()))
	}
	b := f.built[firstKey(f)]
	if b.untrustedFor([]string{"big"}) != "gha-big_u" || b.untrusted[b.root] != "gha_u" {
		t.Fatal(b.untrusted)
	}
}

// The untrusted twin requires the preset, may use any backend, and
// offers no host volumes; its name fits the hub's limit.
func TestUntrustedProfile(t *testing.T) {
	p := untrustedOf(hub.Profile{Backends: []string{"sysbox"}, Volumes: map[string]hub.HostVolume{"d": {Path: "/d"}}}, []string{"sysbox", "kata"})
	want, _ := sandbox.Preset(UntrustedPreset)
	if p.Volumes != nil || len(p.Backends) != 2 || p.Require.Missing(want).Len() != 0 {
		t.Fatalf("%+v", p)
	}
	long := untrustedName(strings.Repeat("x", 32))
	if len(long) != 32 || !strings.HasSuffix(long, "_u") {
		t.Fatal(long)
	}
}

func TestHelpers(t *testing.T) {
	if prefixOf("a") == prefixOf("b") || len(prefixOf("a")) != 9 {
		t.Fatal(prefixOf("a"))
	}
	if holdsAll([]string{"a"}, nil) {
		t.Fatal("no labels matched")
	}
	got := agentEnv(map[string]string{"RUNBOX_DOCKER": "d", "PATH": "/x"})
	if len(got) != 1 || got["RUNBOX_DOCKER"] != "d" {
		t.Fatal(got)
	}
	d := testDeps(nil, "")
	d.mkdir = func(string, os.FileMode) error { return nil }
	d.executable = func() (string, error) { return "", errors.New("no exe") }
	if _, err := agentHostPath(d, map[string]string{}); err == nil {
		t.Fatal("executable error lost")
	}
}

// The soak instance's config (deploy/soak, RFC 011) loads and routes as it
// says: runs-on linux on the root profile, big on the aux one.
func TestSoakConfig(t *testing.T) {
	src, err := os.ReadFile("../../../deploy/soak/config.yaml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, exe := fixture(t, string(src))
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}}
	b, err := build(testDeps(e, exe), "", cfg, map[string]string{})
	if err != nil {
		t.Fatal(err)
	}
	if b.profileFor([]string{"linux"}) != b.root || b.profileFor([]string{"big"}) == b.root || b.res.GlobalMax != 12 {
		t.Fatal(b.profileFor([]string{"linux"}), b.profileFor([]string{"big"}), b.res.GlobalMax)
	}
}
