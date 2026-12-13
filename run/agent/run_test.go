package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func ok(lines ...string) script {
	return func(_ context.Context, p Proc, _ *fakeHost) (int, error) {
		say(p.Stdout, lines...)
		return 0, nil
	}
}

func exit(code int) script {
	return func(context.Context, Proc, *fakeHost) (int, error) { return code, nil }
}

const fileCmds = `on: push
env: {W: wf, SHARED: wf}
jobs:
  a:
    runs-on: x
    env: {J: "${{ github.ref }}", SHARED: job}
    outputs:
      v: ${{ steps.gen.outputs.v }}
      multi: ${{ steps.gen.outputs.multi }}
      tok: ${{ steps.gen.outputs.tok }}
    steps:
      - id: gen
        run: gen
      - name: use ${{ steps.gen.outputs.v }}
        env: {S: "${{ env.FROM_STEP }}"}
        run: use
`

func TestFileCommands(t *testing.T) {
	h := newHost()
	h.scripts["gen"] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
		h.appendTo(p, "GITHUB_OUTPUT", "v=1\nmulti<<EOF\nl1\nl2\nEOF\n")
		h.appendTo(p, "RUNBOX_OUTPUT", "tok=the-secret\n")
		h.appendTo(p, "GITHUB_ENV", "FROM_STEP=yes\n")
		h.appendTo(p, "GITHUB_PATH", "/opt/a\n/opt/b\n")
		h.appendTo(p, "GITHUB_STEP_SUMMARY", "# done the-secret\n")
		return 0, nil
	}
	var used Proc
	h.scripts["use"] = func(_ context.Context, p Proc, _ *fakeHost) (int, error) { used = p; return 0, nil }
	cfg := Config{BaseEnv: map[string]string{"PATH": "/bin"}, Secrets: map[string]string{"T": "the-secret"}}
	res, rec := runWorkflow(t, context.Background(), fileCmds, h, cfg)
	if res.Conclusion != Success || res.Err != nil {
		t.Fatalf("%+v", res)
	}
	if res.Outputs["v"] != "1" || res.Outputs["multi"] != "l1\nl2" || len(res.Outputs) != 2 {
		t.Fatalf("outputs %q", res.Outputs)
	}
	checkEnv(t, used)
	checkFileEvents(t, rec)
	if len(h.files) != 0 {
		t.Fatalf("temp files left: %v", h.files)
	}
}

func checkEnv(t *testing.T, used Proc) {
	t.Helper()
	for k, want := range map[string]string{"W": "wf", "J": "main", "SHARED": "job", "FROM_STEP": "yes", "S": "yes",
		"PATH": "/opt/b:/opt/a:/bin", "CI": "true", "GITHUB_WORKSPACE": "/w"} {
		if got := envOf(used, k); got != want {
			t.Errorf("%s=%q, want %q", k, got, want)
		}
	}
	if used.Dir != "/w" || used.Args[0] != "bash" {
		t.Fatalf("%+v", used)
	}
}

func checkFileEvents(t *testing.T, rec *recorder) {
	t.Helper()
	if s := rec.of(EvSummary); len(s) != 1 || s[0].Text != "# done ***\n" || s[0].Step != 1 {
		t.Fatalf("%+v", s)
	}
	if o := rec.of(EvOutput); len(o) != 3 || o[1].Key != "tok" || o[1].Value != Mask {
		t.Fatalf("%+v", o)
	}
	if st := rec.of(EvStepStart); st[1].Name != "use 1" || st[0].Name != "Run gen" {
		t.Fatalf("%+v", st)
	}
	checkEnds(t, rec)
}

func checkEnds(t *testing.T, rec *recorder) {
	t.Helper()
	if w := rec.of(EvAnnot); len(w) != 1 || !strings.Contains(w[0].Text, "outputs.tok") || w[0].Level != "warning" {
		t.Fatalf("%+v", w)
	}
	if rec.events[0].Type != EvHello || rec.events[len(rec.events)-1].Type != EvJobEnd {
		t.Fatal("hello / job-end")
	}
}

func TestLogsAndCommands(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    steps:
      - run: talk
`
	h := newHost()
	h.scripts["talk"] = func(_ context.Context, p Proc, _ *fakeHost) (int, error) {
		say(p.Stdout, "token is s3cret", "::add-mask::dyn-value", "now dyn-value", "::group::G", "::endgroup::",
			"::warning file=a.go,line=3::careful s3cret", "::error::bad", "::notice title=x::fyi", "::debug::hidden",
			"::stop-commands::tok", "::error::not a command", "::tok::", "::unknown::x", "::bad")
		p.Stdout.Write([]byte("no newline\r"))
		say(p.Stderr, "err line")
		return 0, nil
	}
	_, rec := runWorkflow(t, context.Background(), src, h, Config{Secrets: map[string]string{"A": "s3cret", "B": "x"}})
	want := strings.Join([]string{"stdout:token is ***", "stdout:now ***", "stdout:▸ G", "stdout:::error::not a command",
		"stdout:::unknown::x", "stdout:::bad", "stderr:err line", "stdout:no newline"}, "\n")
	if got := rec.logs(1); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	a := rec.of(EvAnnot)
	if len(a) != 3 || a[0].Level != "warning" || a[0].File != "a.go" || a[0].Line != 3 || a[0].Text != "careful ***" ||
		a[1].Level != "error" || a[2].Level != "notice" {
		t.Fatalf("%+v", a)
	}
}

const statusFlow = `on: push
jobs:
  a:
    runs-on: x
    steps:
      - {id: s1, run: "%s"}
      - {id: s2, run: ok}
      - {id: s3, if: failure(), run: ok}
      - {id: s4, if: always(), run: ok}
      - {id: s5, if: "steps.s1.outcome == 'failure'", run: ok}
      - {id: s6, if: "always() && steps.s1.conclusion == 'success'", run: ok}
`

func TestStepStatus(t *testing.T) {
	h := newHost()
	h.scripts["ok"] = ok()
	h.scripts["fail"] = exit(3)
	res, rec := runWorkflow(t, context.Background(), strings.Replace(statusFlow, "%s", "fail", 1), h, Config{})
	if res.Conclusion != Failure || res.ExitCode != 3 {
		t.Fatalf("%+v", res)
	}
	if got := rec.ends(); got != "failure/failure skipped/skipped success/success success/success skipped/skipped skipped/skipped" {
		t.Fatal(got)
	}
	res, rec = runWorkflow(t, context.Background(), strings.Replace(statusFlow, "%s", "ok", 1), h, Config{})
	if res.Conclusion != Success || rec.ends() != "success/success success/success skipped/skipped success/success skipped/skipped success/success" {
		t.Fatal(rec.ends())
	}
}

func TestContinueOnError(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    steps:
      - {id: f, run: fail, continue-on-error: true}
      - {if: "steps.f.outcome == 'failure' && steps.f.conclusion == 'success'", run: ok}
      - {run: fail, continue-on-error: "${{ fromJSON('{') }}"}
`
	h := newHost()
	h.scripts["ok"], h.scripts["fail"] = ok(), exit(1)
	res, rec := runWorkflow(t, context.Background(), src, h, Config{})
	if res.Conclusion != Failure || rec.ends() != "failure/success success/success failure/failure" {
		t.Fatal(rec.ends())
	}
}

func TestStepRetry(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    steps:
      - {run: flaky, retry: {attempts: 3, backoff: 2s, on: [75]}}
`
	h := newHost()
	n := 0
	h.scripts["flaky"] = func(context.Context, Proc, *fakeHost) (int, error) {
		n++
		if n < 3 {
			return 75, nil
		}
		return 0, nil
	}
	var slept []time.Duration
	sleep := func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }
	res, rec := runWorkflow(t, context.Background(), src, h, Config{Sleep: sleep})
	if res.Conclusion != Success || n != 3 || len(slept) != 2 || slept[0] != 2*time.Second || !strings.Contains(rec.logs(1), "attempt 3 of 3") {
		t.Fatal(res, n, slept)
	}
	if end := rec.of(EvStepEnd)[0]; end.Attempt != 3 {
		t.Fatalf("step-end attempt: %+v", end)
	}
	stop := func(context.Context, time.Duration) error { return context.Canceled }
	n = 0
	if _, rec := runWorkflow(t, context.Background(), src, h, Config{Sleep: stop}); rec.ends() != "cancelled/cancelled" {
		t.Fatal(rec.ends())
	}
}

func TestStepTimeoutAndCancel(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    steps:
      - {timeout-minutes: 0.0001, run: hang}
      - {if: always(), run: ok}
`
	h := newHost()
	h.scripts["ok"] = ok()
	h.scripts["hang"] = func(ctx context.Context, _ Proc, _ *fakeHost) (int, error) {
		<-ctx.Done()
		return -1, ctx.Err()
	}
	res, rec := runWorkflow(t, context.Background(), src, h, Config{})
	if res.Conclusion != Failure || rec.ends() != "failure/failure success/success" || !strings.Contains(rec.of(EvAnnot)[0].Text, "timeout") {
		t.Fatal(rec.ends())
	}
	ctx, cancel := context.WithCancel(context.Background())
	h.scripts["hang"] = func(ctx context.Context, _ Proc, _ *fakeHost) (int, error) {
		cancel()
		<-ctx.Done()
		return -1, ctx.Err()
	}
	src = strings.Replace(src, "timeout-minutes: 0.0001, ", "", 1) + "      - {run: ok}\n"
	res, rec = runWorkflow(t, ctx, src, h, Config{})
	if res.Conclusion != Cancelled || rec.ends() != "cancelled/cancelled success/success skipped/skipped" {
		t.Fatal(res.Conclusion, rec.ends())
	}
}

func TestDefaultsAndShells(t *testing.T) {
	src := `on: push
defaults: {run: {shell: sh, working-directory: wf}}
jobs:
  a:
    runs-on: x
    defaults: {run: {working-directory: /abs}}
    steps:
      - run: ok
      - {run: ok, shell: "python", working-directory: sub}
      - {run: ok, shell: "perl {0}"}
`
	h := newHost()
	h.scripts["ok"] = ok()
	if res, _ := runWorkflow(t, context.Background(), src, h, Config{}); res.Conclusion != Success {
		t.Fatal(res)
	}
	got := []string{}
	for _, p := range h.started {
		got = append(got, p.Args[0]+"@"+p.Dir)
	}
	if strings.Join(got, " ") != "sh@/abs python@/w/sub perl@/abs" || !strings.HasSuffix(h.started[1].Args[1], ".py") {
		t.Fatal(got)
	}
}

func TestStepErrors(t *testing.T) {
	bad := `"${{ fromJSON('{') }}"`
	for name, c := range map[string]struct {
		step string
		host func(*fakeHost)
		want string
	}{
		"if":        {"{if: " + bad + ", run: ok}", nil, "if: "},
		"env":       {"{env: {X: " + bad + "}, run: ok}", nil, "env: X"},
		"retry":     {"{retry: {attempts: " + bad + "}, run: ok}", nil, "retry.attempts"},
		"timeout":   {"{timeout-minutes: 0, run: ok}", nil, "not positive"},
		"run":       {"{run: " + bad + "}", nil, "run: "},
		"shell":     {"{shell: " + bad + ", run: ok}", nil, "shell: "},
		"shell bad": {"{shell: zsh, run: ok}", nil, "unknown shell"},
		"workdir":   {"{working-directory: " + bad + ", run: ok}", nil, "working-directory"},
		"temp":      {"{run: ok}", func(h *fakeHost) { h.tempErr = errBoom }, "boom"},
		"write":     {"{run: ok}", func(h *fakeHost) { h.writeErr = errBoom }, "boom"},
		"start":     {"{run: ok}", func(h *fakeHost) { h.startErr = errBoom }, "start bash: boom"},
		"read":      {"{run: ok}", func(h *fakeHost) { h.readErr = errBoom }, "GITHUB_OUTPUT: boom"},
		"output":    {"{run: badout}", nil, "GITHUB_OUTPUT: line 1"},
		"envfile":   {"{run: badenv}", nil, "GITHUB_ENV: line 1"},
		"proc err":  {"{run: procerr}", nil, "boom"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost()
			h.scripts["ok"] = ok()
			h.scripts["badout"] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
				h.appendTo(p, "GITHUB_OUTPUT", "junk\n")
				return 0, nil
			}
			h.scripts["badenv"] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
				h.appendTo(p, "GITHUB_ENV", "junk\n")
				return 0, nil
			}
			h.scripts["procerr"] = func(context.Context, Proc, *fakeHost) (int, error) { return 0, errBoom }
			if c.host != nil {
				c.host(h)
			}
			res, rec := runWorkflow(t, context.Background(), "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - "+c.step+"\n", h, Config{})
			a := rec.of(EvAnnot)
			if res.Conclusion != Failure || len(a) == 0 || !strings.Contains(a[0].Text, c.want) {
				t.Fatalf("%+v %+v", res, a)
			}
		})
	}
}

func TestWorkspaceError(t *testing.T) {
	res, rec := runWorkflow(t, context.Background(), "on: push\njobs:\n  a: {runs-on: x, steps: [{run: ok}]}\n", newHost(), Config{Workdir: "/fail"})
	if res.Conclusion != Failure || !strings.Contains(rec.of(EvAnnot)[0].Text, "workspace: boom") {
		t.Fatal(res)
	}
}

func TestJobErrors(t *testing.T) {
	bad := `"${{ fromJSON('{') }}"`
	for name, src := range map[string]string{
		"workflow env": "on: push\nenv: {X: " + bad + "}\njobs:\n  a:\n    runs-on: x\n    steps: [{run: ok}]\n",
		"job output":   "on: push\njobs:\n  a:\n    runs-on: x\n    outputs: {o: " + bad + "}\n    steps: [{run: ok}]\n",
	} {
		h := newHost()
		h.scripts["ok"] = ok()
		res, rec := runWorkflow(t, context.Background(), src, h, Config{})
		if res.Conclusion != Failure || len(rec.of(EvAnnot)) != 1 {
			t.Fatal(name, res)
		}
	}
}

func TestSinkError(t *testing.T) {
	h := newHost()
	h.scripts["ok"] = ok("hi")
	w := mustParse(t, "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{name: n, run: ok}]\n")
	res := Run(context.Background(), Config{Host: h, Sink: &recorder{err: errBoom}, Workdir: "/w"}, Request{Workflow: w, Job: w.Jobs[0]})
	if !errors.Is(res.Err, errBoom) || res.Conclusion != Success {
		t.Fatal(res)
	}
}

// job.services comes from the runner; job.status is the agent's own.
func TestJobContextFromRunner(t *testing.T) {
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - run: echo ${{ job.services.db.ports['5432'] }}-${{ job.status }}\n"
	h := newHost()
	ran := false
	h.scripts["echo 5432-success"] = func(context.Context, Proc, *fakeHost) (int, error) { ran = true; return 0, nil }
	svc := map[string]any{"services": map[string]any{"db": map[string]any{"ports": map[string]any{"5432": "5432"}}}, "status": "x"}
	res, rec := runWorkflowWith(t, src, h, map[string]any{"job": svc})
	if res.Conclusion != Success || !ran {
		t.Fatalf("%+v %+v", res, rec.events)
	}
}
