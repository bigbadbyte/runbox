// Package local is the exec.Runner that runs a job's steps on this host,
// in-process, with no sandbox: the agent's code with agent.OSHost. It is
// for trusted workflows and development (`runbox run -runner local`); it
// isolates nothing, so it is never picked unless asked for by name, and it
// refuses jobs that ask for isolation or limits (container, sandbox,
// resources, services, volumes; caches without a cache store): it would
// silently drop them.
package local

import (
	"context"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/internal/refuse"
	"github.com/bigbadbyte/runbox/run/store"
	"github.com/bigbadbyte/runbox/run/transfer"
)

// refused are the keys the local runner can't honour.
var refused = []refuse.Rule{refuse.Container, refuse.Services, refuse.Sandbox, refuse.Resources, refuse.Volumes,
	refuse.Uses}

// Config configures a Runner.
type Config struct {
	Workdir string            // the workspace (GITHUB_WORKSPACE)
	TempDir string            // scripts and file command files ("": os.TempDir())
	BaseEnv map[string]string // the steps' base environment
	Secrets map[string]string
	// NoNative runs every action as it is (agent.Config.NoNative).
	NoNative bool
	// Events receives every agent event of an instance (nil: dropped).
	Events func(instance string, e agent.Event)
	// Caches keep the jobs' caches (nil: jobs with caches: are refused,
	// actions/cache runs as it is).
	Caches store.Caches
	// Artifacts keep the run's artifacts, as run RunID (nil: the artifact
	// actions run as they are).
	Artifacts store.Artifacts
	RunID     string
}

// Runner implements exec.Runner.
type Runner struct{ cfg Config }

// New returns a runner.
func New(cfg Config) *Runner { return &Runner{cfg: cfg} }

// RunJob implements exec.Runner.
func (r *Runner) RunJob(ctx context.Context, in exec.Instance) exec.Outcome {
	rules := refused
	if r.cfg.Caches == nil {
		rules = append(rules[:len(rules):len(rules)], refuse.Caches)
	}
	if err := refuse.Check("local", in.Job, rules...); err != nil {
		return exec.Outcome{Result: exec.Failure, Err: err}
	}
	sink := agent.SinkFunc(func(e agent.Event) error {
		if r.cfg.Events != nil {
			r.cfg.Events(in.Name, agent.MarkAttempt(e, in.Attempt))
		}
		return nil
	})
	src, base := actions.FromEnv(r.cfg.BaseEnv)
	cfg := agent.Config{Host: agent.OSHost{TempDir: r.cfg.TempDir}, Sink: sink, Workdir: r.cfg.Workdir, BaseEnv: base,
		Secrets: agent.JobSecrets(in.Job, in.SecretsOr(r.cfg.Secrets)), Actions: src, Mask: []string{r.cfg.BaseEnv[actions.EnvToken]},
		NoNative: r.cfg.NoNative}
	if st := (transfer.Stores{Caches: r.cfg.Caches, Artifacts: r.cfg.Artifacts, Run: r.cfg.RunID, Packer: transfer.Local{}}); len(st.Names()) > 0 {
		cfg.Transfers = st
	}
	res := agent.Run(ctx, cfg, agent.Request{Workflow: in.Workflow, Job: in.Job, Contexts: in.Contexts})
	out := exec.Outcome{Result: exec.Failure, ExitCode: res.ExitCode, Outputs: res.Outputs, Err: res.Err}
	switch res.Conclusion {
	case agent.Success:
		out.Result = exec.Success
	case agent.Cancelled:
		out.Result = exec.Cancelled
	}
	return out
}
