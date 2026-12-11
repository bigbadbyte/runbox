package agent

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
)

// Conclusions of a step or a job (GitHub's names).
const (
	Success   = "success"
	Failure   = "failure"
	Cancelled = "cancelled"
	Skipped   = "skipped"
)

// Config is the agent's machine side.
type Config struct {
	Host Host
	Sink Sink
	// Workdir is the job's workspace (GITHUB_WORKSPACE, the default
	// working directory).
	Workdir string
	// BaseEnv is the box's own environment (PATH, HOME, ...).
	BaseEnv map[string]string
	// Secrets is the secrets context; every value is masked.
	Secrets map[string]string
	// Sleep waits between step retries (nil: a timer honouring ctx).
	Sleep func(ctx context.Context, d time.Duration) error
	// Actions fetches the actions of `uses: owner/repo@ref` steps (nil:
	// such steps fail). Local actions (`uses: ./path`) need none.
	Actions actions.Source
	// NoNative runs every action as it is: no native replacement (such as
	// git for actions/checkout).
	NoNative bool
	// Mask are more values to mask (not secrets: no step sees them).
	Mask []string
	// Transfers moves caches (job caches:, actions/cache) and artifacts
	// (actions/upload-artifact, download-artifact). nil, or a store it
	// lacks: a job with caches: fails, the actions run as they are.
	Transfers Transfers
}

// Request is the job to run.
type Request struct {
	Workflow *spec.Workflow
	Job      *spec.Job
	// Contexts from the executor: github, runbox, inputs, vars, needs,
	// matrix, strategy (JSON-shaped).
	Contexts map[string]any
}

// Result is how the job ended. Outputs are the job's outputs:, evaluated
// in the box; an output that would reveal a secret is dropped.
type Result struct {
	Conclusion string
	ExitCode   int // the first failing step's exit code
	Outputs    map[string]string
	Err        error // the sink failed: events were lost
}

// Run runs req's steps in order and reports each through cfg.Sink.
// Cancelling ctx kills the running step; later steps run only if their
// if: uses always() or cancelled().
func Run(ctx context.Context, cfg Config, req Request) Result {
	if cfg.Sleep == nil {
		cfg.Sleep = eval.Sleep
	}
	j := newJobRun(cfg, req)
	j.send(Event{Type: EvHello, Protocol: Protocol})
	err := j.setup()
	if err == nil {
		err = j.restoreCaches(ctx)
	}
	if err != nil {
		j.annotate(0, "error", err.Error())
		j.top.status = Failure
	} else {
		j.pre(ctx)
		for i, s := range req.Job.Steps {
			j.top.step(ctx, i+1, s)
		}
		j.post(ctx)
		if ctx.Err() == nil && j.top.status == "" {
			j.saveCaches(ctx)
		}
	}
	return j.finish(ctx)
}

// jobRun is one Run's state. Steps run one at a time; only send and the
// masker are used from the output goroutines.
type jobRun struct {
	cfg       Config
	req       Request
	masker    *Masker
	env       map[string]string      // workflow env, job env, then GITHUB_ENV
	boxEnv    map[string]string      // container.env, over the box's own
	paths     []string               // GITHUB_PATH entries, newest first
	top       *frame                 // the job's own steps
	actions   actions.Source         // cfg.Actions, each ref fetched once
	acts      map[*spec.Step]*action // the job's own action steps, loaded once
	posts     []hook                 // post hooks, in queue order
	eventPath string                 // GITHUB_EVENT_PATH
	built     map[string]bool        // Docker actions' images built by this job
	caches    []*jobCache            // the job's caches:, once restored
	mu        sync.Mutex
	sendErr   error
}

func newJobRun(cfg Config, req Request) *jobRun {
	m := NewMasker()
	for _, v := range cfg.Secrets {
		m.Add(v)
	}
	for _, v := range cfg.Mask {
		m.Add(v)
	}
	req.Contexts = withToken(req.Contexts, cfg.Secrets["GITHUB_TOKEN"])
	j := &jobRun{cfg: cfg, req: req, masker: m, env: map[string]string{}, acts: map[*spec.Step]*action{}, built: map[string]bool{}}
	j.top = newFrame(j)
	if cfg.Actions != nil {
		j.actions = &actions.Memo{Source: cfg.Actions}
	}
	return j
}

// withToken sets github.token to tok (secrets.GITHUB_TOKEN, as on GitHub)
// when the github context has none; the contexts are copied, not changed.
func withToken(ctxs map[string]any, tok string) map[string]any {
	gh, _ := ctxs["github"].(map[string]any)
	if tok == "" || gh["token"] != nil {
		return ctxs
	}
	out := make(map[string]any, len(ctxs)+1)
	for k, v := range ctxs {
		out[k] = v
	}
	g := make(map[string]any, len(gh)+1)
	for k, v := range gh {
		g[k] = v
	}
	g["token"] = tok
	out["github"] = g
	return out
}

// setup evaluates container.env (the box's environment, as on GitHub: not
// in the env context), then the workflow's and the job's env:.
func (j *jobRun) setup() error {
	if err := j.cfg.Host.MkdirAll(j.cfg.Workdir); err != nil {
		return fmt.Errorf("workspace: %w", err)
	}
	if err := j.writeEvent(); err != nil {
		return err
	}
	if c := j.req.Job.Container; c != nil && len(c.Env) > 0 {
		vals, err := eval.Map(c.Env, j.top.exprEnv(nil, ""))
		if err != nil {
			return fmt.Errorf("jobs.%s.container.env: %w", j.req.Job.ID, err)
		}
		j.boxEnv = vals
	}
	for _, layer := range []struct {
		what string
		m    map[string]spec.String
	}{{"env", j.req.Workflow.Env}, {"jobs." + j.req.Job.ID + ".env", j.req.Job.Env}} {
		vals, err := eval.Map(layer.m, j.top.exprEnv(nil, ""))
		if err != nil {
			return fmt.Errorf("%s: %w", layer.what, err)
		}
		for k, v := range vals {
			j.env[k] = v
		}
	}
	return nil
}

// send stamps and sends an event; the first sink error is kept.
func (j *jobRun) send(e Event) {
	e.Time = time.Now().UTC()
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.cfg.Sink.Send(e); err != nil && j.sendErr == nil {
		j.sendErr = err
	}
}

func (j *jobRun) annotate(step int, level, text string) {
	j.send(Event{Type: EvAnnot, Step: step, Level: level, Text: j.masker.Apply(text)})
}

// finish evaluates the job's outputs and sends job-end.
func (j *jobRun) finish(ctx context.Context) Result {
	res := Result{Conclusion: Success, ExitCode: j.top.exitCode, Outputs: map[string]string{}}
	switch {
	case ctx.Err() != nil:
		res.Conclusion = Cancelled
	case j.top.status == Failure:
		res.Conclusion = Failure
	}
	env := j.top.exprEnv(nil, j.top.status)
	for _, k := range sortedKeys(j.req.Job.Outputs) {
		v, err := eval.String(j.req.Job.Outputs[k], env)
		switch {
		case err != nil:
			j.annotate(0, "error", fmt.Sprintf("outputs.%s: %v", k, err))
			res.Conclusion = Failure
		case j.masker.Apply(v) != v:
			j.annotate(0, "warning", fmt.Sprintf("outputs.%s: skipped, it contains a secret", k))
		default:
			res.Outputs[k] = v
		}
	}
	if j.eventPath != "" {
		j.cfg.Host.Remove(j.eventPath) //nolint:errcheck // best effort
	}
	j.send(Event{Type: EvJobEnd, Conclusion: res.Conclusion, ExitCode: res.ExitCode, Outputs: res.Outputs})
	res.Err = j.sendErr
	return res
}
