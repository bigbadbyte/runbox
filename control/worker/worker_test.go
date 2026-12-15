package worker

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

const wf = `on: workflow_dispatch
jobs:
  build: {runs-on: x, steps: [{run: a}, {run: b}]}
  test: {runs-on: x, needs: build, steps: [{run: c}]}
  docs: {runs-on: x, if: "false", steps: [{run: d}]}
`

var bg = context.Background()

type clock struct{}

func (clock) Now() time.Time { return time.Now() }

type fixture struct {
	q  *sched.Queue
	st store.Store
	w  *Worker
}

func newFixture(t *testing.T, runner exec.RunnerFunc) *fixture {
	t.Helper()
	f := &fixture{q: sched.New(clock{}, time.Minute), st: store.NewMemory()}
	loc := ledger.Local{Store: f.st, Queue: f.q}
	f.w = &Worker{Name: "w1", Queue: loc, Ledger: loc, Dir: t.TempDir(), Heartbeat: 5 * time.Millisecond, Poll: time.Millisecond,
		Runner: func(j Job) (exec.Runner, error) {
			return exec.RunnerFunc(func(ctx context.Context, in exec.Instance) exec.Outcome {
				if _, err := os.Stat(j.Workdir); err != nil {
					t.Error("workdir:", err)
				}
				for i := range in.Job.Steps {
					j.Events(in.Name, agent.Event{Type: agent.EvStepStart, Step: i + 1})
					j.Events(in.Name, agent.Event{Type: agent.EvLog, Step: i + 1, Text: "hi"})
					j.Events(in.Name, agent.Event{Type: agent.EvStepEnd, Step: i + 1})
				}
				return runner(ctx, in)
			}), nil
		}}
	return f
}

func (f *fixture) submit(t *testing.T, id, src string) {
	t.Helper()
	run := store.Run{ID: id, Workflow: "ci", Source: []byte(src), State: store.Queued, Inputs: map[string]any{"x": 1.0}}
	for _, j := range []struct {
		n string
		s int
	}{{"build", 2}, {"test", 1}, {"docs", 1}} {
		run.Jobs = append(run.Jobs, store.Job{Name: j.n, State: store.Queued, Steps: j.s})
	}
	if err := f.st.CreateRun(bg, run); err != nil {
		t.Fatal(err)
	}
	if _, err := f.q.Enqueue(sched.Item{ID: id}); err != nil {
		t.Fatal(err)
	}
}

func ok(context.Context, exec.Instance) exec.Outcome { return exec.Outcome{Result: exec.Success} }

func jobStates(r store.Run) string {
	var out []string
	for _, j := range r.Jobs {
		out = append(out, string(j.State))
	}
	return strings.Join(out, " ")
}

func TestRun(t *testing.T) {
	f := newFixture(t, ok)
	f.w.Dir += "/missing/yet" // made on first use
	f.submit(t, "r1", wf)
	ran, err := f.w.Once(bg)
	if !ran || err != nil {
		t.Fatal(ran, err)
	}
	r, _ := f.st.GetRun(bg, "r1")
	if r.State != store.Succeeded || jobStates(r) != "succeeded succeeded skipped" || r.Jobs[0].Done != 2 ||
		r.Jobs[0].Started.IsZero() || r.Finished.IsZero() {
		t.Fatalf("%+v", r)
	}
	if s, _ := f.q.State("r1"); s != sched.Done {
		t.Fatal(s)
	}
	checkEvents(t, f)
}

func checkEvents(t *testing.T, f *fixture) {
	t.Helper()
	evs, _ := f.st.Events(bg, "r1", 0, 0)
	if len(evs) != 2+9 || evs[0].Type != "state" || evs[1].Job != "build" || evs[len(evs)-1].Type != "state" ||
		!strings.Contains(string(evs[2].Data), `"text":"hi"`) {
		t.Fatal(evs)
	}
	if ran, err := f.w.Once(bg); ran || err != nil {
		t.Fatal("empty queue:", ran, err)
	}
	entries, _ := os.ReadDir(f.w.Dir)
	if len(entries) != 0 {
		t.Fatal("workspace left:", entries)
	}
}

func TestFailure(t *testing.T) {
	f := newFixture(t, func(_ context.Context, in exec.Instance) exec.Outcome {
		if in.Job.ID == "build" {
			return exec.Outcome{Result: exec.Failure}
		}
		return exec.Outcome{Result: exec.Success}
	})
	f.submit(t, "r1", wf)
	if _, err := f.w.Once(bg); err != nil {
		t.Fatal(err)
	}
	r, _ := f.st.GetRun(bg, "r1")
	if r.State != store.Failed || jobStates(r) != "failed skipped skipped" {
		t.Fatalf("%+v", r)
	}
}

// A run cancelled through the store stops; its state stays cancelled.
func TestCancelWhileRunning(t *testing.T) {
	started := make(chan struct{})
	f := newFixture(t, func(ctx context.Context, _ exec.Instance) exec.Outcome {
		close(started)
		<-ctx.Done()
		return exec.Outcome{Result: exec.Cancelled}
	})
	f.submit(t, "r1", wf)
	go func() {
		<-started
		_, _ = f.st.UpdateRun(bg, "r1", func(r *store.Run) error { r.State = store.Cancelled; return nil })
		_ = f.q.Cancel("r1")
	}()
	if _, err := f.w.Once(bg); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Cancelled {
		t.Fatal(r.State)
	}
}

// A run cancelled before a worker started it is just completed.
func TestCancelledBeforeStart(t *testing.T) {
	f := newFixture(t, ok)
	f.submit(t, "r1", wf)
	_, _ = f.st.UpdateRun(bg, "r1", func(r *store.Run) error { r.State = store.Cancelled; return nil })
	if ran, err := f.w.Once(bg); !ran || err != nil {
		t.Fatal(ran, err)
	}
	if s, _ := f.q.State("r1"); s != sched.Done {
		t.Fatal(s)
	}
}

// A lost lease stops the run with an error and leaves its state alone.
func TestLeaseLost(t *testing.T) {
	started := make(chan struct{})
	f := newFixture(t, func(ctx context.Context, _ exec.Instance) exec.Outcome {
		close(started)
		<-ctx.Done()
		return exec.Outcome{Result: exec.Cancelled}
	})
	f.submit(t, "r1", wf)
	go func() {
		<-started
		_ = f.q.Cancel("r1") // the queue item ends without the store knowing
	}()
	if _, err := f.w.Once(bg); err == nil || !strings.Contains(err.Error(), "lease lost") {
		t.Fatal(err)
	}
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Running {
		t.Fatal(r.State)
	}
}

// A worker shutting down leaves the run to the next lease.
func TestShutdown(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	f := newFixture(t, func(ctx context.Context, _ exec.Instance) exec.Outcome {
		cancel()
		<-ctx.Done()
		return exec.Outcome{Result: exec.Cancelled}
	})
	f.submit(t, "r1", wf)
	if _, err := f.w.Once(ctx); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Running {
		t.Fatal(r.State)
	}
	// Rerun: the jobs start over.
	f2 := newFixture(t, ok)
	f2.st = f.st
	f2.w.Ledger = ledger.Local{Store: f.st, Queue: f2.q}
	_, _ = f.st.UpdateRun(bg, "r1", func(r *store.Run) error { r.Jobs[0].Done = 2; return nil })
	_, _ = f2.q.Enqueue(sched.Item{ID: "r1"})
	if _, err := f2.w.Once(bg); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.st.GetRun(bg, "r1"); r.State != store.Succeeded || r.Jobs[0].Done != 2 {
		t.Fatalf("%+v", r)
	}
}

func TestRunErrors(t *testing.T) {
	for name, c := range map[string]struct {
		src    string
		runner RunnerFactory
		dir    string
		want   string
	}{
		"parse":  {src: "jobs: 1", want: "workflow"},
		"plan":   {src: strings.Replace(wf, "needs: build", "needs: nope", 1), want: "nope"},
		"runner": {src: wf, runner: func(Job) (exec.Runner, error) { return nil, errors.New("no runner") }, want: "no runner"},
		"dir":    {src: wf, dir: "/nonexistent/dir", want: "nonexistent"},
	} {
		f := newFixture(t, ok)
		if c.runner != nil {
			f.w.Runner = c.runner
		}
		if c.dir != "" {
			f.w.Dir = c.dir
		}
		f.submit(t, "r1", c.src)
		if _, err := f.w.Once(bg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		r, _ := f.st.GetRun(bg, "r1")
		evs, _ := f.st.Events(bg, "r1", 0, 0)
		if r.State != store.Failed || !strings.Contains(string(evs[len(evs)-1].Data), c.want) || jobStates(r) != "cancelled cancelled cancelled" {
			t.Errorf("%s: %+v %s", name, r, evs[len(evs)-1].Data)
		}
		if s, _ := f.q.State("r1"); s != sched.Done {
			t.Errorf("%s: queue %s", name, s)
		}
	}
}

func TestServe(t *testing.T) {
	f := newFixture(t, ok)
	f.submit(t, "r1", wf)
	f.submit(t, "r2", "jobs: 1")
	ctx, cancel := context.WithCancel(bg)
	var mu sync.Mutex
	var errs []error
	done := make(chan struct{})
	go func() {
		f.w.Serve(ctx, func(err error) { mu.Lock(); errs = append(errs, err); mu.Unlock() })
		close(done)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s1, _ := f.q.State("r1")
		s2, _ := f.q.State("r2")
		mu.Lock()
		reported := len(errs) > 0 // r2's failure is reported after its item is done
		mu.Unlock()
		if s1 == sched.Done && s2 == sched.Done && reported {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("not served", s1, s2)
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(errs) != 1 {
		t.Fatal(errs)
	}
}
