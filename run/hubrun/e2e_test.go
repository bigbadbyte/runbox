package hubrun

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/sandboxtest"
	"github.com/bigbadbyte/runbox/spec"
)

// The RFC 006 end to end with sandboxtest.Fake: a native actions/checkout of
// a repository holding a composite action, a node20 action standing in for
// actions/setup-go@v5 (fetched by actions.Git; Node is a shell script that
// plays it), then the composite.

const e2eWorkflow = `on: push
jobs:
  a:
    runs-on: x
    outputs: {said: "${{ steps.h.outputs.said }}", ref: "${{ steps.co.outputs.ref }}"}
    steps:
      - {id: co, uses: actions/checkout@v4}
      - {id: go, uses: actions/setup-go@v5, with: {go-version: "1.22"}}
      - {shell: sh, run: 'go version; test "${{ steps.go.outputs.go-version }}" = 1.22'}
      - {id: h, uses: ./.github/actions/hello, with: {who: runbox}}
`

const helloAction = `inputs: {who: {required: true}}
outputs: {said: {value: "${{ steps.s.outputs.said }}"}}
runs:
  using: composite
  steps:
    - {id: s, shell: sh, run: 'echo "said=hello ${{ inputs.who }} $(cat README)" >> "$GITHUB_OUTPUT"'}
`

const setupGoAction = `inputs: {go-version: {}}
outputs: {go-version: {}}
runs: {using: node20, main: dist/setup/index.js, post: dist/cache-save/index.js}
`

// fakeNode plays setup-go: main puts a go on PATH, sets an output and
// state; post reports the state.
const fakeNode = `#!/bin/sh
v=$(tr '\0' '\n' < /proc/$$/environ | sed -n 's/^INPUT_GO-VERSION=//p')
case "$1" in
*/setup/index.js)
  mkdir -p "$RUNNER_TOOL_CACHE/go/bin"
  printf '#!/bin/sh\necho go version go%s\n' "$v" > "$RUNNER_TOOL_CACHE/go/bin/go"
  chmod +x "$RUNNER_TOOL_CACHE/go/bin/go"
  echo "$RUNNER_TOOL_CACHE/go/bin" >> "$GITHUB_PATH"
  echo "go-version=$v" >> "$GITHUB_OUTPUT"
  echo "saved=yes" >> "$GITHUB_STATE" ;;
*/cache-save/index.js) echo "post saved=$STATE_saved" ;;
*) exit 9 ;;
esac
`

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := osexec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// repo makes forge/<name> with files, committed on main, tagged tag.
func repo(t *testing.T, forge, name, tag string, files map[string]string) {
	t.Helper()
	dir := filepath.Join(forge, name)
	for p, s := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	gitIn(t, dir, "add", ".")
	gitIn(t, dir, "commit", "-q", "-m", "x")
	if tag != "" {
		gitIn(t, dir, "tag", tag)
	}
}

func e2eHandler(t *testing.T, forge, node string) sandboxtest.Handler {
	return func(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		in, req, err := agent.ReadInput(p.Stdin)
		if err != nil {
			return sandbox.ExitStatus{Code: agent.ExitBadInput}, nil
		}
		tmp := t.TempDir()
		cfg := agent.Config{Host: agent.OSHost{TempDir: tmp}, Sink: agent.NewJSONSink(p.Stdout), Workdir: in.Workdir,
			BaseEnv: map[string]string{"PATH": os.Getenv("PATH"), "TMPDIR": tmp, agent.EnvNode: node}, Secrets: in.Secrets,
			Actions: actions.Git{Base: "file://" + forge, Cache: t.TempDir()}, NoNative: in.NoNative}
		res := agent.Run(ctx, cfg, req)
		return sandbox.ExitStatus{Code: agent.ExitCode(res.Conclusion)}, nil
	}
}

func TestEndToEndActions(t *testing.T) {
	if _, err := osexec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	forge := t.TempDir()
	repo(t, forge, "o/r", "", map[string]string{"README": "from-repo", ".github/actions/hello/action.yml": helloAction})
	repo(t, forge, "actions/setup-go", "v5", map[string]string{"action.yml": setupGoAction, "dist/setup/index.js": "", "dist/cache-save/index.js": ""})
	node := filepath.Join(t.TempDir(), "node")
	if err := os.WriteFile(node, []byte(fakeNode), 0o755); err != nil {
		t.Fatal(err)
	}
	hb := newHub(t, e2eHandler(t, forge, node))
	w, ds := spec.Parse("w.yml", []byte(e2eWorkflow))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	r := New(Config{Hub: hb, Client: "cli", Profile: "ci", Agent: "/runbox/agent", Prefix: "t", File: "w.yml", Source: []byte(e2eWorkflow),
		Workdir: t.TempDir(), Events: func(_ string, e agent.Event) {
			mu.Lock()
			logs = append(logs, e.Text)
			mu.Unlock()
		}})
	gh := map[string]any{"repository": "o/r", "server_url": "file://" + forge, "ref": "refs/heads/main", "event_name": "push"}
	rep := exec.Run(context.Background(), p, exec.Config{Runner: r, Contexts: map[string]any{"github": gh}})
	a := rep.Job("a")
	all := strings.Join(logs, "\n")
	if rep.Result != exec.Success || a.Outputs["said"] != "hello runbox from-repo" || a.Outputs["ref"] != "refs/heads/main" ||
		!strings.Contains(all, "post saved=yes") || !strings.Contains(all, "runs natively") {
		t.Fatalf("%+v\n%s", a, all)
	}
}
