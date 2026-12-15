package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/worker"
	"github.com/bigbadbyte/runbox/run/exec"
)

const runWF = `on:
  workflow_dispatch:
    inputs:
      n: {type: number, default: 1}
      flag: {type: boolean}
      color: {type: choice, options: [red, blue]}
jobs:
  build:
    runs-on: x
    outputs: {v: "${{ steps.s.outputs.v }}"}
    steps:
      - id: s
        shell: sh
        run: |
          echo "n=${{ inputs.n }} color=${{ inputs.color }} var=${{ vars.V }} tok=${{ secrets.TOKEN }}"
          echo "v=ok" >> "$GITHUB_OUTPUT"
  test:
    runs-on: x
    needs: build
    strategy: {matrix: {k: [1]}}
    steps:
      - shell: sh
        run: test "${{ needs.build.outputs.v }}" = ok
`

func runRoot(files map[string]string) Command {
	return NewGroup("runbox", "test").Add(runCmd{
		readFile: func(name string) ([]byte, error) {
			s, ok := files[name]
			if !ok {
				return nil, os.ErrNotExist
			}
			return []byte(s), nil
		},
		getwd:   func() (string, error) { return os.TempDir(), nil },
		environ: func() []string { return []string{"PATH=" + os.Getenv("PATH"), "USER=me", "junk"} },
	})
}

func TestRunLocal(t *testing.T) {
	files := map[string]string{"w.yml": runWF, "s.env": "# comment\n\nTOKEN=tok-9\n"}
	r := run(t, runRoot(files), "", "run", "-runner", "local", "-secret-file", "s.env", "-input", "color=blue",
		"-input", "flag=true", "-var", "V=x", "-workdir", t.TempDir(), "w.yml")
	if r.code != ExitOK || !strings.Contains(r.stdout, "n=1 color=blue var=x tok=***") ||
		!strings.Contains(r.stdout, "workflow: success") || strings.Contains(r.stdout, "tok-9") {
		t.Fatalf("%+v", r)
	}
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-q", "-job", "build", "w.yml")
	if r.code != ExitOK || strings.Contains(r.stdout, "color=") || strings.Contains(r.stdout, "test") {
		t.Fatalf("%+v", r)
	}
}

func TestRunLogDirAndSecretEnv(t *testing.T) {
	files := map[string]string{"w.yml": runWF}
	dir := filepath.Join(t.TempDir(), "logs")
	r := run(t, runRoot(files), "", "run", "-runner", "local", "-q", "-job", "build", "-secret-env", "USER", "-log-dir", dir, "w.yml")
	if r.code != ExitOK {
		t.Fatalf("%+v", r)
	}
	ev, _ := os.ReadFile(filepath.Join(dir, "build.jsonl"))
	rep, _ := os.ReadFile(filepath.Join(dir, "report.json"))
	if !strings.Contains(string(ev), "n=1 color=") || !strings.Contains(string(rep), `"result": "success"`) {
		t.Fatalf("%s\n%s", ev, rep)
	}
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o600)
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-log-dir", filepath.Join(file, "x"), "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "-log-dir") {
		t.Fatalf("%+v", r)
	}
	bad := t.TempDir()
	_ = os.Mkdir(filepath.Join(bad, "build.jsonl"), 0o700)
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-job", "build", "-log-dir", bad, "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "-log-dir") {
		t.Fatalf("%+v", r)
	}
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-secret-env", "NOPE", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "secret NOPE") {
		t.Fatalf("%+v", r)
	}
}

func TestRunFailure(t *testing.T) {
	files := map[string]string{"w.yml": "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{shell: sh, run: 'echo hi; exit 3'}]\n"}
	r := run(t, runRoot(files), "", "run", "-runner", "local", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stdout, "process exited with code 3") || !strings.Contains(r.stdout, "◀ failure") ||
		!strings.Contains(r.stdout, "workflow: failure") {
		t.Fatalf("%+v", r)
	}
}

// Retried jobs and steps say which attempt each line belongs to.
func TestRunRetryAttempts(t *testing.T) {
	files := map[string]string{"w.yml": `on: push
jobs:
  a:
    runs-on: x
    retry: {attempts: 2}
    steps: [{shell: sh, run: 'echo try; exit 3', retry: {attempts: 2}}]
`}
	r := run(t, runRoot(files), "", "run", "-runner", "local", "w.yml")
	for _, want := range []string{"[a] ◀ failure (attempt 2)", "[a#2] ▶ ", "[a#2] ◀ failure (attempt 2)"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("no %q in %+v", want, r)
		}
	}
}

func TestRunDryRun(t *testing.T) {
	r := run(t, runRoot(map[string]string{"w.yml": runWF}), "", "run", "-dry-run", "w.yml")
	if r.code != ExitOK || r.stdout != "build\ntest (needs build) [matrix]\n" {
		t.Fatalf("%+v", r)
	}
}

func TestRunErrors(t *testing.T) {
	files := map[string]string{"w.yml": runWF, "bad.yml": "jobs: [", "bad.env": "nokey\n",
		"req.yml": "on:\n  workflow_call:\n    inputs: {r: {type: string, required: true}}\njobs:\n  a: {runs-on: x, steps: [{run: x}]}\n"}
	for name, c := range map[string]struct {
		args []string
		code int
		want string
	}{
		"no file":     {[]string{"run"}, ExitUsage, "usage"},
		"bad flag":    {[]string{"run", "-nope"}, ExitUsage, "flag provided"},
		"missing":     {[]string{"run", "-dry-run", "x.yml"}, ExitFail, "not exist"},
		"invalid":     {[]string{"run", "bad.yml"}, ExitFail, "error"},
		"unknown job": {[]string{"run", "-job", "zz", "w.yml"}, ExitFail, "zz"},
		"runner":      {[]string{"run", "w.yml"}, ExitFail, "-runner \"\""},
		"secret file": {[]string{"run", "-runner", "local", "-secret-file", "nofile", "w.yml"}, ExitFail, "secret file"},
		"secret line": {[]string{"run", "-runner", "local", "-secret-file", "bad.env", "w.yml"}, ExitFail, "bad.env:1"},
		"input pair":  {[]string{"run", "-runner", "local", "-input", "x", "w.yml"}, ExitFail, "name=value"},
		"undeclared":  {[]string{"run", "-runner", "local", "-input", "x=1", "w.yml"}, ExitFail, "no such input"},
		"number":      {[]string{"run", "-runner", "local", "-input", "n=x", "w.yml"}, ExitFail, "not a number"},
		"boolean":     {[]string{"run", "-runner", "local", "-input", "flag=x", "w.yml"}, ExitFail, "true or false"},
		"choice":      {[]string{"run", "-runner", "local", "-input", "color=x", "w.yml"}, ExitFail, "options"},
		"var":         {[]string{"run", "-runner", "local", "-var", "=1", "w.yml"}, ExitFail, "-var"},
		"required":    {[]string{"run", "-runner", "local", "req.yml"}, ExitFail, "required"},
	} {
		t.Run(name, func(t *testing.T) {
			r := run(t, runRoot(files), "", c.args...)
			if r.code != c.code || !strings.Contains(r.stderr, c.want) {
				t.Fatalf("%+v", r)
			}
		})
	}
}

func TestRunWorkdirErrors(t *testing.T) {
	files := map[string]string{"w.yml": runWF}
	cmd := runCmd{readFile: func(string) ([]byte, error) { return []byte(files["w.yml"]), nil },
		getwd: func() (string, error) { return "", errors.New("gone") }, environ: os.Environ}
	r := run(t, NewGroup("runbox", "t").Add(cmd), "", "run", "-runner", "local", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "gone") {
		t.Fatalf("%+v", r)
	}
	RegisterRunner("test-broken", func(RunContext) (exec.Runner, error) { return nil, errors.New("no hub") })
	r = run(t, runRoot(files), "", "run", "-runner", "test-broken", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "no hub") {
		t.Fatalf("%+v", r)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("want duplicate panic")
		}
	}()
	RegisterRunner("local", nil)
}

func TestRunDefaults(t *testing.T) {
	c := runCmd{}.withDefaults()
	if c.readFile == nil || c.getwd == nil || c.environ == nil {
		t.Fatal("defaults")
	}
	var m multiFlag
	_ = m.Set("x")
	if m.String() != "x" {
		t.Fatal(m)
	}
}

func TestRunNative(t *testing.T) {
	var got []RunContext
	RegisterRunner("test-native", func(rc RunContext) (exec.Runner, error) {
		got = append(got, rc)
		return nil, errors.New("stop")
	})
	files := map[string]string{"w.yml": runWF}
	run(t, runRoot(files), "", "run", "-runner", "test-native", "w.yml")
	run(t, runRoot(files), "", "run", "-runner", "test-native", "-native=false", "-config", "/etc/c.yaml", "w.yml")
	if len(got) != 2 || got[0].NoNative || !got[1].NoNative || got[0].Config != "" || got[1].Config != "/etc/c.yaml" {
		t.Fatal(got)
	}
}

// The local runner has no sandbox: it refuses untrusted runs (Q32).
func TestLocalRefusesUntrusted(t *testing.T) {
	r := run(t, runRoot(map[string]string{"w.yml": runWF}), "", "run", "-runner", "local", "-untrusted", "w.yml")
	if r.code != ExitFail || !strings.Contains(r.stderr, "untrusted") {
		t.Fatalf("%+v", r)
	}
	ws, err := newWorkers(workerSpec{runner: "local", workdir: t.TempDir(), prefix: "p-", n: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ws[0].Runner(worker.Job{Run: store.Run{ID: "r", Untrusted: true}}); !errors.Is(err, ErrUntrustedUnboxed) {
		t.Fatal(err)
	}
	if strings.Join(ws[0].Labels, ",") != sched.AnyLabel {
		t.Fatal(ws[0].Labels)
	}
	RegisterSandboxRunner("test-boxed", func(RunContext) (exec.Runner, error) { return nil, nil })
	ws, _ = newWorkers(workerSpec{runner: "test-boxed", workdir: t.TempDir(), prefix: "p-", n: 1})
	if strings.Join(ws[0].Labels, ",") != sched.AnyLabel+","+sched.UntrustedLabel {
		t.Fatal(ws[0].Labels)
	}
}

func TestNewWorkersNoNative(t *testing.T) {
	var got RunContext
	RegisterRunner("test-native-w", func(rc RunContext) (exec.Runner, error) {
		got = rc
		return nil, errors.New("stop")
	})
	caches := cacheStore(t.TempDir())
	ws, err := newWorkers(workerSpec{runner: "test-native-w", workdir: t.TempDir(), prefix: "p-", n: 1, noNative: true, caches: caches, config: "c.yaml"})
	if err != nil || len(ws) != 1 {
		t.Fatal(ws, err)
	}
	arts := artifactStore(t.TempDir())
	_, _ = ws[0].Runner(worker.Job{Run: store.Run{ID: "r7"}, Artifacts: arts})
	if !got.NoNative || got.Caches != caches || got.Artifacts != arts || got.RunID != "r7" || got.Config != "c.yaml" {
		t.Fatalf("%+v", got)
	}
	// the runner sees this process's environment, the steps none of it
	if got.HostEnv["PATH"] == "" || len(got.Env) != 0 {
		t.Fatalf("%v %v", got.HostEnv["PATH"], got.Env)
	}
}

// TestRunCacheDir: -cache-dir lets the local runner run caches:, the
// second run restoring what the first saved.
func TestRunCacheDir(t *testing.T) {
	wf := "on: push\njobs:\n  a:\n    runs-on: x\n    caches: [{key: k, paths: [d]}]\n    steps:\n" +
		"      - {shell: sh, run: 'test -f d/f && echo was-restored || { mkdir -p d; echo x > d/f; }'}\n"
	files := map[string]string{"w.yml": wf}
	cache := t.TempDir()
	r := run(t, runRoot(files), "", "run", "-runner", "local", "-workdir", t.TempDir(), "w.yml")
	if r.code == ExitOK || !strings.Contains(r.stdout, "caches") {
		t.Fatalf("no store: %+v", r)
	}
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-cache-dir", cache, "-workdir", t.TempDir(), "w.yml")
	if r.code != ExitOK || !strings.Contains(r.stdout, "Cache saved with key: k") {
		t.Fatalf("%+v", r)
	}
	r = run(t, runRoot(files), "", "run", "-runner", "local", "-cache-dir", cache, "-workdir", t.TempDir(), "w.yml")
	if r.code != ExitOK || !strings.Contains(r.stdout, "was-restored") {
		t.Fatalf("%+v", r)
	}
}

// TestRunArtifacts: -artifacts lets one job download what an earlier job
// uploaded; each invocation is its own run.
func TestRunArtifacts(t *testing.T) {
	wf := `on: push
jobs:
  up:
    runs-on: x
    steps:
      - {shell: sh, run: 'mkdir -p out && echo payload-${{ github.run_id }} > out/f'}
      - uses: actions/upload-artifact@v4
        with: {name: bits, path: out}
  down:
    runs-on: x
    needs: up
    steps:
      - uses: actions/download-artifact@v4
        with: {name: bits, path: got}
      - {shell: sh, run: 'cat got/f'}
`
	files := map[string]string{"w.yml": wf}
	arts := t.TempDir()
	for range 2 {
		r := run(t, runRoot(files), "", "run", "-runner", "local", "-artifacts", arts, "-workdir", t.TempDir(), "w.yml")
		if r.code != ExitOK || !strings.Contains(r.stdout, "Artifact bits has been successfully uploaded!") ||
			!strings.Contains(r.stdout, "payload-") || strings.Contains(r.stdout, "payload-local") {
			t.Fatalf("%+v", r)
		}
	}
	if runs, _ := os.ReadDir(arts); len(runs) != 2 {
		t.Fatal(len(runs))
	}
}
