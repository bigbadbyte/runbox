package exec

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// fake is a scripted Runner: per instance name, the outcome; it records
// what ran and the contexts it saw.
type fake struct {
	mu       sync.Mutex
	outcomes map[string]Outcome
	block    map[string]bool // wait for ctx.Done, then report Cancelled
	ran      []string
	seen     map[string]map[string]any
	running  int32
	peak     int32
	calls    map[string]int
}

func newFake() *fake {
	return &fake{outcomes: map[string]Outcome{}, block: map[string]bool{}, seen: map[string]map[string]any{}, calls: map[string]int{}}
}

func (f *fake) RunJob(ctx context.Context, in Instance) Outcome {
	n := atomic.AddInt32(&f.running, 1)
	defer atomic.AddInt32(&f.running, -1)
	for {
		p := atomic.LoadInt32(&f.peak)
		if n <= p || atomic.CompareAndSwapInt32(&f.peak, p, n) {
			break
		}
	}
	f.mu.Lock()
	f.ran = append(f.ran, in.Name)
	f.seen[in.Name] = in.Contexts
	f.calls[in.Name]++
	o, ok := f.outcomes[in.Name]
	block := f.block[in.Name]
	f.mu.Unlock()
	if block {
		<-ctx.Done()
		return Outcome{Result: Cancelled}
	}
	time.Sleep(time.Millisecond) // let siblings overlap
	if !ok {
		o = Outcome{Result: Success}
	}
	return o
}

func (f *fake) ranSorted() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]string(nil), f.ran...)
	sort.Strings(out)
	return strings.Join(out, ",")
}

func planOf(t *testing.T, src string, jobs ...string) *plan.Plan {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	p, err := plan.New(w, jobs...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func results(r *Report) string {
	var out []string
	for _, j := range r.Jobs {
		out = append(out, j.ID+"="+string(j.Result))
	}
	return strings.Join(out, " ")
}

func run(t *testing.T, src string, f *fake, cfg Config) *Report {
	t.Helper()
	cfg.Runner = f
	return Run(context.Background(), planOf(t, src), cfg)
}

const chain = `on: push
jobs:
  build:
    runs-on: x
    outputs: {v: "${{ steps.s.outputs.v }}"}
    steps: [{id: s, run: a}]
  test:
    runs-on: x
    needs: build
    steps: [{run: a}]
  report:
    runs-on: x
    needs: test
    if: always()
    steps: [{run: a}]
  notify:
    runs-on: x
    needs: test
    if: failure()
    steps: [{run: a}]
  after:
    runs-on: x
    needs: report
    steps: [{run: a}]
`

func TestStatusModel(t *testing.T) {
	for name, c := range map[string]struct {
		fail string
		want string
	}{
		"all ok":      {"", "build=success test=success report=success notify=skipped after=success"},
		"build fails": {"build", "build=failure test=skipped report=success notify=skipped after=success"},
		"test fails":  {"test", "build=success test=failure report=success notify=success after=success"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake()
			if c.fail != "" {
				f.outcomes[c.fail] = Outcome{Result: Failure, ExitCode: 1}
			}
			r := run(t, chain, f, Config{})
			if got := results(r); got != c.want {
				t.Fatalf("\n got %s\nwant %s", got, c.want)
			}
			if want := map[bool]Result{true: Success, false: Failure}[c.fail == ""]; r.Result != want {
				t.Fatal(r.Result)
			}
		})
	}
}

// A skipped need is neither success() nor failure(): a plain job after it
// is skipped, an always() job runs.
func TestSkippedNeeds(t *testing.T) {
	src := `on: push
jobs:
  a: {runs-on: x, if: "false", steps: [{run: a}]}
  b: {runs-on: x, needs: a, steps: [{run: a}]}
  c: {runs-on: x, needs: a, if: failure(), steps: [{run: a}]}
  d: {runs-on: x, needs: a, if: always(), steps: [{run: a}]}
`
	r := run(t, src, newFake(), Config{})
	if got := results(r); got != "a=skipped b=skipped c=skipped d=success" || r.Result != Success {
		t.Fatal(got, r.Result)
	}
}

func TestOutputsBetweenJobs(t *testing.T) {
	src := `on: push
jobs:
  gen:
    runs-on: x
    outputs: {list: "${{ steps.s.outputs.list }}"}
    steps: [{id: s, run: a}]
  use:
    runs-on: x
    needs: gen
    if: needs.gen.outputs.list != ''
    strategy:
      matrix:
        v: ${{ fromJSON(needs.gen.outputs.list) }}
    steps: [{run: a}]
`
	f := newFake()
	f.outcomes["gen"] = Outcome{Result: Success, Outputs: map[string]string{"list": `["a","b"]`}}
	r := run(t, src, f, Config{Contexts: map[string]any{"github": map[string]any{"ref": "main"}}})
	if r.Result != Success || f.ranSorted() != "gen,use (a),use (b)" {
		t.Fatal(results(r), f.ranSorted())
	}
	checkContexts(t, f.seen["use (b)"])
	if j := r.Job("use"); len(j.Instances) != 2 || r.Job("nope") != nil {
		t.Fatal(j)
	}
}

func checkContexts(t *testing.T, ctx map[string]any) {
	t.Helper()
	needs := ctx["needs"].(map[string]any)["gen"].(map[string]any)
	strat := ctx["strategy"].(map[string]any)
	if needs["result"] != "success" || needs["outputs"].(map[string]any)["list"] != `["a","b"]` ||
		ctx["matrix"].(map[string]any)["v"] != "b" || strat["job-index"] != 1.0 || strat["job-total"] != 2.0 ||
		strat["fail-fast"] != true || strat["max-parallel"] != 2.0 || ctx["github"] == nil {
		t.Fatalf("%+v", ctx)
	}
}

func TestMergeOutputs(t *testing.T) {
	got := mergeOutputs([]InstanceReport{
		{Outputs: map[string]string{"a": "1", "b": "x"}},
		{Outputs: map[string]string{"a": "", "b": "y"}},
	})
	if got["a"] != "1" || got["b"] != "y" {
		t.Fatal(got)
	}
}

const matrixJob = `on: push
jobs:
  m:
    runs-on: x
    strategy:
      %s
      matrix: {n: [1, 2, 3, 4]}
    steps: [{run: a}]
`

func TestFailFast(t *testing.T) {
	f := newFake()
	f.outcomes["m (1)"] = Outcome{Result: Failure, ExitCode: 1}
	for _, n := range []string{"m (2)", "m (3)", "m (4)"} {
		f.block[n] = true
	}
	r := run(t, fmt.Sprintf(matrixJob, ""), f, Config{})
	j := r.Job("m")
	if j.Result != Failure || j.Instances[0].Result != Failure || j.Instances[3].Result != Cancelled {
		t.Fatalf("%+v", j.Instances)
	}
}

func TestNoFailFast(t *testing.T) {
	f := newFake()
	f.outcomes["m (1)"] = Outcome{Result: Failure, ExitCode: 1}
	r := run(t, fmt.Sprintf(matrixJob, "fail-fast: false"), f, Config{})
	j := r.Job("m")
	if j.Result != Failure || j.Instances[1].Result != Success || f.ranSorted() != "m (1),m (2),m (3),m (4)" {
		t.Fatalf("%+v %s", j.Instances, f.ranSorted())
	}
}

func TestMaxParallel(t *testing.T) {
	f := newFake()
	run(t, fmt.Sprintf(matrixJob, "max-parallel: 1"), f, Config{})
	if f.peak != 1 {
		t.Fatal(f.peak)
	}
	f = newFake()
	run(t, fmt.Sprintf(matrixJob, ""), f, Config{MaxParallel: 2})
	if f.peak > 2 || f.ranSorted() != "m (1),m (2),m (3),m (4)" {
		t.Fatal(f.peak)
	}
}

func TestContinueOnError(t *testing.T) {
	src := `on: push
jobs:
  a: {runs-on: x, continue-on-error: "${{ matrix.n == 1 }}", strategy: {fail-fast: false, matrix: {n: [1, 2]}}, steps: [{run: a}]}
`
	f := newFake()
	f.outcomes["a (1)"] = Outcome{Result: Failure}
	r := run(t, src, f, Config{})
	if r.Result != Success {
		t.Fatal(results(r))
	}
	f.outcomes["a (2)"] = Outcome{Result: Failure}
	if r := run(t, src, f, Config{}); r.Result != Failure {
		t.Fatal(results(r))
	}
}

func TestRetry(t *testing.T) {
	src := `on: push
jobs:
  a: {runs-on: x, retry: {attempts: 3, backoff: 1s, on: [137]}, steps: [{run: a}]}
`
	var slept []time.Duration
	sleep := func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	f := newFake()
	f.outcomes["a"] = Outcome{Result: Failure, ExitCode: 137}
	if r := run(t, src, f, Config{Sleep: sleep}); r.Result != Failure || f.calls["a"] != 3 || len(slept) != 2 || slept[0] != time.Second {
		t.Fatal(f.calls, slept)
	}
	f = newFake()
	f.outcomes["a"] = Outcome{Result: Failure, ExitCode: 1}
	if run(t, src, f, Config{Sleep: sleep}); f.calls["a"] != 1 {
		t.Fatal("exit 1 is not retried", f.calls)
	}
	stop := func(context.Context, time.Duration) error { return context.Canceled }
	f = newFake()
	f.outcomes["a"] = Outcome{Result: Failure, ExitCode: 137}
	if r := run(t, src, f, Config{Sleep: stop}); r.Result != Cancelled {
		t.Fatal(results(r))
	}
}

func TestTimeout(t *testing.T) {
	src := `on: push
jobs:
  a: {runs-on: x, timeout-minutes: 0.0001, steps: [{run: a}]}
`
	f := newFake()
	f.block["a"] = true
	r := run(t, src, f, Config{})
	if j := r.Job("a"); j.Result != Failure || !errors.Is(j.Instances[0].Err, ErrTimeout) {
		t.Fatalf("%+v", j)
	}
}

func TestCancelRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f := newFake()
	f.block["build"] = true
	done := make(chan *Report)
	go func() { done <- Run(ctx, planOf(t, chain), Config{Runner: f}) }()
	for {
		f.mu.Lock()
		started := len(f.ran) > 0
		f.mu.Unlock()
		if started {
			break
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	r := <-done
	// report is always(): it still runs. after has no status function, so in
	// a cancelled run it is cancelled although its need succeeded (GitHub).
	if got := results(r); got != "build=cancelled test=cancelled report=success notify=cancelled after=cancelled" || r.Result != Cancelled {
		t.Fatal(got, r.Result)
	}
}

func TestJobErrors(t *testing.T) {
	for name, c := range map[string]struct{ job, want string }{
		"if":           {`if: "${{ fromJSON('{') }}"`, "if: "},
		"matrix":       {`strategy: {matrix: {x: "${{ fromJSON('{') }}"}}`, "strategy.matrix: "},
		"fail-fast":    {`strategy: {fail-fast: "${{ fromJSON('{') }}", matrix: {x: [1]}}`, "strategy.fail-fast"},
		"max-parallel": {`strategy: {max-parallel: "${{ fromJSON('{') }}"}`, "strategy.max-parallel"},
		"max NaN":      {`strategy: {max-parallel: "${{ 'x' }}"}`, "not a number"},
		"timeout":      {`timeout-minutes: "${{ fromJSON('{') }}"`, "timeout-minutes"},
		"timeout zero": {`timeout-minutes: 0`, "not positive"},
		"attempts":     {`retry: {attempts: "${{ fromJSON('{') }}"}`, "retry.attempts"},
		"continue":     {`continue-on-error: "${{ fromJSON('{') }}"`, "continue-on-error"},
	} {
		t.Run(name, func(t *testing.T) {
			src := "on: push\njobs:\n  a:\n    runs-on: x\n    " + c.job + "\n    steps: [{run: a}]\n"
			f := newFake()
			f.outcomes["a"] = Outcome{Result: Failure}
			r := run(t, src, f, Config{})
			j := r.Job("a")
			err := j.Err
			if err == nil && len(j.Instances) > 0 {
				err = j.Instances[0].Err
			}
			if j.Result != Failure || err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("%+v %v", j, err)
			}
		})
	}
}

func TestRetryBackoffError(t *testing.T) {
	_, err := retryOf(&spec.Retry{Backoff: spec.String{Value: "soon"}}, nil)
	if err == nil || !strings.Contains(err.Error(), "retry.backoff") {
		t.Fatal(err)
	}
}

func TestSleep(t *testing.T) {
	if err := sleep(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if err := sleep(context.Background(), time.Microsecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleep(ctx, time.Hour); err == nil {
		t.Fatal("want cancelled")
	}
}

func TestRunnerFuncAndConclude(t *testing.T) {
	o := RunnerFunc(func(context.Context, Instance) Outcome { return Outcome{Result: Success} }).RunJob(context.Background(), Instance{})
	if o.Result != Success || conclude(nil) != Skipped || conclude([]InstanceReport{{Result: Cancelled}, {Result: Success}}) != Cancelled {
		t.Fatal("conclude")
	}
	if overall([]*JobReport{{Result: Cancelled}, {Result: Success}}) != Cancelled {
		t.Fatal("overall")
	}
}
