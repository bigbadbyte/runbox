package local

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

const src = `on: push
jobs:
  a:
    runs-on: x
    secrets: [S]
    outputs: {o: "${{ steps.s.outputs.o }}"}
    steps:
      - {id: s, shell: sh, run: 'echo "o=${{ secrets.S }}${{ secrets.HIDDEN }}x" >> "$GITHUB_OUTPUT"; echo ${{ secrets.S }}'}
  b:
    runs-on: x
    needs: a
    steps: [{shell: sh, run: "exit 3"}]
  c:
    runs-on: x
    needs: b
    if: always()
    steps: [{shell: sh, run: "sleep 5"}]
`

func TestLocal(t *testing.T) {
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	r := New(Config{Workdir: t.TempDir(), TempDir: t.TempDir(), BaseEnv: map[string]string{"PATH": os.Getenv("PATH")},
		Secrets: map[string]string{"S": "sss", "HIDDEN": "hhh"},
		Events: func(inst string, e agent.Event) {
			if e.Type == agent.EvLog {
				mu.Lock()
				logs = append(logs, inst+":"+e.Text)
				mu.Unlock()
			}
		}})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rep := exec.Run(ctx, p, exec.Config{Runner: exec.RunnerFunc(func(ctx context.Context, in exec.Instance) exec.Outcome {
		if in.Job.ID == "c" {
			c, stop := context.WithCancel(ctx)
			stop()
			return r.RunJob(c, in)
		}
		return r.RunJob(ctx, in)
	})})
	a, b, c := rep.Job("a"), rep.Job("b"), rep.Job("c")
	ok := a.Result == exec.Success && a.Outputs["o"] == "" && b.Result == exec.Failure && b.Instances[0].Result == exec.Failure
	if !ok || c.Result != exec.Cancelled {
		t.Fatalf("%+v %+v %+v", a, b, c)
	}
	if strings.Join(logs, "|") != "a:***" {
		t.Fatal(logs)
	}
}

func TestLocalRefusesAndNeedsPath(t *testing.T) {
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	ctx := context.Background()
	boxed := &spec.Job{ID: "x", Container: &spec.Container{}}
	if o := New(Config{}).RunJob(ctx, exec.Instance{Workflow: w, Job: boxed}); o.Result != exec.Failure || o.Err == nil {
		t.Fatal("container: want refused")
	}
	if New(Config{}).RunJob(ctx, exec.Instance{Workflow: w, Job: w.Jobs[0]}).Result != exec.Failure {
		t.Fatal("no PATH: want failure")
	}
}

// A retried job's events say which attempt they belong to.
func TestLocalJobAttempt(t *testing.T) {
	w, _ := spec.Parse("w.yml", []byte(src))
	var mu sync.Mutex
	seen := map[int]int{}
	r := New(Config{Workdir: t.TempDir(), TempDir: t.TempDir(), BaseEnv: map[string]string{"PATH": os.Getenv("PATH")},
		Events: func(_ string, e agent.Event) { mu.Lock(); seen[e.JobAttempt]++; mu.Unlock() }})
	r.RunJob(context.Background(), exec.Instance{Workflow: w, Job: w.Jobs[1], Name: "b", Attempt: 2})
	if seen[2] == 0 || len(seen) != 1 {
		t.Fatal(seen)
	}
	clear(seen)
	r.RunJob(context.Background(), exec.Instance{Workflow: w, Job: w.Jobs[1], Name: "b", Attempt: 1})
	if seen[0] == 0 || len(seen) != 1 {
		t.Fatal("first attempt is unmarked:", seen)
	}
}

func TestLocalNoNative(t *testing.T) {
	w, ds := spec.Parse("w.yml", []byte("on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{uses: actions/checkout@v4}]\n"))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	base := map[string]string{"PATH": os.Getenv("PATH"), actions.EnvURL: t.TempDir() + "/none", actions.EnvCache: t.TempDir()}
	for _, noNative := range []bool{false, true} {
		r := New(Config{Workdir: t.TempDir(), TempDir: t.TempDir(), BaseEnv: base, NoNative: noNative})
		rep := exec.Run(context.Background(), p, exec.Config{Runner: r})
		if want := map[bool]exec.Result{false: exec.Success, true: exec.Failure}[noNative]; rep.Result != want {
			t.Fatalf("noNative=%v: %+v", noNative, rep.Job("a"))
		}
	}
}
