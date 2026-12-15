// Package hubrun is the exec.Runner that runs a job instance in a hub
// sandbox (RFC 004 design 2): it creates one exec-mode sandbox per
// instance, runs the in-box agent there (its binary is bind-mounted by the
// profile), feeds it the job on stdin, decodes its agent/v1 events and
// removes the sandbox when the instance ends.
package hubrun

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/internal/refuse"
	"github.com/bigbadbyte/runbox/run/store"
)

// Sandboxes is what the runner needs of the hub (hub.Hub implements it).
type Sandboxes interface {
	Create(ctx context.Context, client string, j hub.Job) (hub.Handle, hub.Resolved, error)
	Exec(ctx context.Context, client string, h hub.Handle, p sandbox.ProcessSpec) (sandbox.Process, error)
	Delete(ctx context.Context, client string, h hub.Handle) error
}

// ErrNoJobEnd: the agent ended without reporting the job's end.
var ErrNoJobEnd = errors.New("hubrun: the agent sent no job-end")

// Config configures a Runner.
type Config struct {
	Hub     Sandboxes
	Client  string // the hub client
	Profile string // the hub profile; it must bind-mount the agent at Agent
	// ProfileFor, if set, picks each job's hub profile by its runs-on
	// labels (expressions evaluated) instead of Profile; every profile it
	// names mounts the agent.
	ProfileFor func(labels []string) string
	Agent      string // the agent's path inside the box
	Prefix     string // sandbox name prefix (names are Prefix-N, ≤ 31 chars)
	File       string // the workflow's name
	Source     []byte // the workflow's text (the agent parses it again)
	Secrets    map[string]string
	Workdir    string // the workspace inside the box
	// Seed, if set, is a host directory copied into Workdir before each
	// job (runbox run: the directory it runs in, as -runner local uses it).
	// A missing or empty one is skipped.
	Seed string
	// NoNative runs every action as it is (agent.Config.NoNative).
	NoNative bool
	// AgentEnv is more of the agent's environment, over HOME: such
	// as RUNBOX_NODE (the box's Node) and RUNBOX_ACTIONS_* (where actions
	// come from).
	AgentEnv map[string]string
	// Events receives every agent event of an instance (nil: dropped).
	Events func(instance string, e agent.Event)
	// Caches keep the jobs' caches (nil: jobs with caches: are refused,
	// actions/cache runs as it is). The agent packs and unpacks in the box.
	Caches store.Caches
	// Artifacts keep the run's artifacts, as run RunID (nil: the artifact
	// actions run as they are).
	Artifacts store.Artifacts
	RunID     string
	// Services runs the jobs' services (nil: NetworkServices on Hub,
	// Client and Profile).
	Services Services
}

// Runner implements exec.Runner.
type Runner struct {
	cfg Config
	n   atomic.Int64
}

// New returns a runner.
func New(cfg Config) *Runner { return &Runner{cfg: cfg} }

// RunJob implements exec.Runner.
func (r *Runner) RunJob(ctx context.Context, in exec.Instance) exec.Outcome {
	name := fmt.Sprintf("%s-%d", r.cfg.Prefix, r.n.Add(1))
	keys := r.withSecrets(in) // job keys see secrets.* (e.g. credentials); the agent gets its own
	profile, err := r.profile(keys)
	if err != nil {
		return exec.Outcome{Result: exec.Failure, Err: err}
	}
	j, err := jobFor(keys, profile, name, r.refused())
	if err != nil {
		return exec.Outcome{Result: exec.Failure, Err: err}
	}
	svcs, err := servicesFor(keys)
	if err != nil {
		return exec.Outcome{Result: exec.Failure, Err: err}
	}
	j.Start.Hosts = hostsFor(svcs)
	h, err := create(ctx, r.cfg.Hub, r.cfg.Client, j)
	if err != nil {
		return exec.Outcome{Result: failOrCancel(ctx), Err: fmt.Errorf("create sandbox: %w", err)}
	}
	defer r.cfg.Hub.Delete(context.WithoutCancel(ctx), r.cfg.Client, h) //nolint:errcheck // the hub retries removals
	if len(svcs) > 0 {
		started, err := r.services(profile).Start(ctx, h, name, svcs)
		defer r.services(profile).Stop(context.WithoutCancel(ctx), started) // before the job's sandbox goes
		if err != nil {
			return exec.Outcome{Result: failOrCancel(ctx), Err: err}
		}
		in.Contexts = withServices(in.Contexts, started)
	}
	if err := r.seed(ctx, h); err != nil {
		return exec.Outcome{Result: failOrCancel(ctx), Err: err}
	}
	return r.runAgent(ctx, h, in)
}

// withSecrets is in with the secrets the job may see as its secrets
// context, for evaluating job keys on the host.
func (r *Runner) withSecrets(in exec.Instance) exec.Instance {
	ctx := maps.Clone(in.Contexts)
	if ctx == nil {
		ctx = map[string]any{}
	}
	secrets := map[string]any{}
	for k, v := range agent.JobSecrets(in.Job, in.SecretsOr(r.cfg.Secrets)) {
		secrets[k] = v
	}
	ctx["secrets"] = secrets
	in.Contexts = ctx
	return in
}

// profile is the job's hub profile: ProfileFor's pick, else Profile.
func (r *Runner) profile(in exec.Instance) (string, error) {
	if r.cfg.ProfileFor == nil {
		return r.cfg.Profile, nil
	}
	labels, err := runsOn(in)
	if err != nil {
		return "", err
	}
	return r.cfg.ProfileFor(labels), nil
}

// services runs a job's services in its profile.
func (r *Runner) services(profile string) Services {
	if r.cfg.Services != nil {
		return r.cfg.Services
	}
	return NetworkServices{Hub: r.cfg.Hub, Client: r.cfg.Client, Profile: profile}
}

func failOrCancel(ctx context.Context) exec.Result {
	if ctx.Err() != nil {
		return exec.Cancelled
	}
	return exec.Failure
}

// runAgent starts the agent, streams its events and waits for it. When
// ctx ends the agent gets SIGTERM: it cancels its step and reports.
func (r *Runner) runAgent(ctx context.Context, h hub.Handle, in exec.Instance) exec.Outcome {
	input, err := r.input(in)
	if err != nil {
		return exec.Outcome{Result: exec.Failure, Err: err}
	}
	pr, pw := io.Pipe()
	var stderr bytes.Buffer
	stdin, rp := r.newReplies(h, input)
	defer rp.close()
	proc, err := r.cfg.Hub.Exec(context.WithoutCancel(ctx), r.cfg.Client, h, sandbox.ProcessSpec{
		Args: []string{r.cfg.Agent}, Env: r.agentEnv(),
		Stdin: stdin, Stdout: pw, Stderr: &stderr,
	})
	if err != nil {
		return exec.Outcome{Result: exec.Failure, Err: fmt.Errorf("start agent: %w", err)}
	}
	var end *agent.Event
	var decErr error
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer rp.close()
		decErr = agent.Decode(pr, func(e agent.Event) error {
			return r.event(ctx, in.Name, agent.MarkAttempt(e, in.Attempt), &end, rp)
		})
		io.Copy(io.Discard, pr) //nolint:errcheck // drain so the agent never blocks
	}()
	stop := context.AfterFunc(ctx, func() { r.interrupt(h, proc) })
	st, err := proc.Wait(context.WithoutCancel(ctx))
	stop()
	pw.Close()
	wg.Wait()
	o := outcome(end, st, errors.Join(err, decErr), stderr.String())
	if end == nil && ctx.Err() != nil {
		o.Result = exec.Cancelled // stopped before it could report
	}
	return o
}

// interrupt stops the agent: SIGTERM (it cancels its step and reports).
// A backend that can't signal an exec'd process (Docker) has the sandbox
// removed instead, which ends the agent without a report.
func (r *Runner) interrupt(h hub.Handle, proc sandbox.Process) {
	if err := proc.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		_ = r.cfg.Hub.Delete(context.Background(), r.cfg.Client, h) // the hub retries removals
	}
}

// event handles one agent event: requests are answered (not passed
// on); job-end is kept and ends the agent's stdin.
func (r *Runner) event(ctx context.Context, name string, e agent.Event, end **agent.Event, rp *replies) error {
	switch e.Type {
	case agent.EvRequest:
		return rp.answer(ctx, e)
	case agent.EvJobEnd:
		c := e
		*end = &c
		rp.close()
	}
	if r.cfg.Events != nil {
		r.cfg.Events(name, e)
	}
	return nil
}

// agentEnv is the agent's environment: HOME, then AgentEnv. No PATH: the
// engine keeps the image's (golang's has /usr/local/go/bin), as GitHub's
// container jobs do; the agent falls back to the usual one without it.
func (r *Runner) agentEnv() []string {
	env := map[string]string{"HOME": "/root"}
	for k, v := range r.cfg.AgentEnv {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for _, k := range slices.Sorted(maps.Keys(env)) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// outcome reads the job-end event; without one the instance failed.
func outcome(end *agent.Event, st sandbox.ExitStatus, err error, stderr string) exec.Outcome {
	if end == nil {
		if err == nil {
			err = ErrNoJobEnd
		}
		return exec.Outcome{Result: exec.Failure, ExitCode: st.Code, Err: fmt.Errorf("agent (exit %d): %w: %s", st.Code, err, stderr)}
	}
	res := map[string]exec.Result{agent.Success: exec.Success, agent.Cancelled: exec.Cancelled}[end.Conclusion]
	if res == "" {
		res = exec.Failure
	}
	return exec.Outcome{Result: res, ExitCode: end.ExitCode, Outputs: end.Outputs}
}

// input is the agent's stdin: the job and the secrets it may see.
func (r *Runner) input(in exec.Instance) ([]byte, error) {
	b, err := json.Marshal(agent.Input{
		Protocol: agent.Protocol, File: r.cfg.File, Source: string(r.cfg.Source), Job: in.Job.ID,
		Contexts: in.Contexts, Secrets: agent.JobSecrets(in.Job, in.SecretsOr(r.cfg.Secrets)), Workdir: r.cfg.Workdir,
		NoNative: r.cfg.NoNative, Stores: r.stores(nil).Names(),
	})
	if err != nil {
		return nil, fmt.Errorf("agent input: %w", err)
	}
	return b, nil
}

// refused are the keys this runner can't honour with its config.
func (r *Runner) refused() []refuse.Rule {
	if r.cfg.Caches == nil {
		return append(unsupported, refuse.Caches)
	}
	return unsupported
}
