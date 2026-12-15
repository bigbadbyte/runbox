package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/logs"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/run/secrets"
	"github.com/bigbadbyte/runbox/run/store"
	"github.com/bigbadbyte/runbox/spec"
)

// RunnerFactory builds the exec.Runner of `runbox run -runner <name>`
// (add a runner: register a factory).
type RunnerFactory func(rc RunContext) (exec.Runner, error)

// RunContext is what a runner factory gets.
type RunContext struct {
	File    string
	Source  []byte
	Workdir string
	Secrets map[string]string
	Env     map[string]string // the steps' base environment (runbox run: the caller's)
	// HostEnv is this process's environment, for the runner's own settings
	// (e.g. the hub runner's RUNBOX_INSTANCE); never given to steps.
	HostEnv map[string]string
	Events  func(instance string, e agent.Event)
	// NoNative: run every action as it is (-native=false).
	NoNative bool
	// Caches keep job caches (-cache-dir; nil: none).
	Caches store.Caches
	// Artifacts keep the run's artifacts as run RunID (-artifacts; nil:
	// none).
	Artifacts store.Artifacts
	RunID     string
	// Config is the runner's configuration file (-config; "": none): the
	// hub runner's sandbox profiles.
	Config string
	// Untrusted: the run comes from an untrusted source (a fork pull
	// request; -untrusted). A runner without a sandbox must refuse it; a
	// sandboxing runner runs it under the strictest isolation (Q32).
	Untrusted bool
}

// ErrUntrustedUnboxed: a runner without a sandbox got an untrusted run.
var ErrUntrustedUnboxed = errors.New("an untrusted run needs a sandboxing runner (e.g. -runner hub); this runner has no sandbox")

// configUsage is the -config flag's help.
const configUsage = "the runner's configuration file (-runner hub: the sandbox profiles, the adapter's config.yaml)"

// cacheDirUsage is the -cache-dir flag's help.
const cacheDirUsage = "keep job caches (caches:, actions/cache) in files under this directory (\"\": none)"

// cacheStore is the -cache-dir directory (nil: none).
func cacheStore(dir string) store.Caches {
	if dir == "" {
		return nil
	}
	return store.CacheDir{Dir: dir}
}

var (
	runnersMu sync.RWMutex
	runners   = map[string]RunnerFactory{}
	// sandboxing are the runners that box every job and enforce
	// RunContext.Untrusted themselves.
	sandboxing = map[string]bool{}
)

// RegisterSandboxRunner adds a runner that runs every job in a sandbox
// and runs untrusted runs under the strictest isolation: workers using it
// also lease untrusted runs (sched.UntrustedLabel).
func RegisterSandboxRunner(name string, f RunnerFactory) {
	RegisterRunner(name, f)
	runnersMu.Lock()
	defer runnersMu.Unlock()
	sandboxing[name] = true
}

// workerLabels are the default labels of a runner's workers: any run, and
// untrusted ones too if the runner sandboxes.
func workerLabels(runner string) []string {
	runnersMu.RLock()
	defer runnersMu.RUnlock()
	if sandboxing[runner] {
		return []string{sched.AnyLabel, sched.UntrustedLabel}
	}
	return []string{sched.AnyLabel}
}

// RegisterRunner adds a runner by name; duplicates panic.
func RegisterRunner(name string, f RunnerFactory) {
	runnersMu.Lock()
	defer runnersMu.Unlock()
	if _, dup := runners[name]; dup {
		panic("cli: duplicate runner " + name)
	}
	runners[name] = f
}

func runnerNames() string {
	runnersMu.RLock()
	defer runnersMu.RUnlock()
	return strings.Join(sortedNames(runners), ", ")
}

// runCmd is `runbox run`.
type runCmd struct {
	readFile func(string) ([]byte, error)
	getwd    func() (string, error)
	environ  func() []string
}

func (runCmd) Name() string    { return "run" }
func (runCmd) Summary() string { return "run a workflow's jobs; exit 0 if it succeeded" }

// runFlags are the parsed flags of `runbox run`.
type runFlags struct {
	jobs, inputs, vars, secretFiles, secretEnvs multiFlag
	runner, workdir, logDir, cacheDir, artDir   string
	config                                      string
	dryRun, quiet, native, untrusted            bool
}

func (c runCmd) Run(ctx context.Context, args []string, io IO) int {
	c = c.withDefaults()
	fs := flags("runbox run", "[flags] <workflow.yml>", io)
	var f runFlags
	fs.Var(&f.jobs, "job", "run only this job and what it needs (repeatable)")
	fs.Var(&f.inputs, "input", "an input, name=value (repeatable)")
	fs.Var(&f.vars, "var", "a configuration variable, name=value (repeatable)")
	fs.Var(&f.secretFiles, "secret-file", "a file of NAME=value secret lines (repeatable)")
	fs.Var(&f.secretEnvs, "secret-env", "a secret taken from the environment variable NAME (repeatable)")
	fs.StringVar(&f.logDir, "log-dir", "", "also keep each job's events (JSON lines) and report.json here")
	fs.StringVar(&f.runner, "runner", "", "where jobs run: "+runnerNames()+" (required unless -dry-run)")
	fs.StringVar(&f.workdir, "workdir", "", "the workspace (default: the current directory)")
	fs.StringVar(&f.config, "config", "", configUsage)
	fs.BoolVar(&f.dryRun, "dry-run", false, "print the plan and exit")
	fs.BoolVar(&f.untrusted, "untrusted", false, "run as an untrusted run (as a fork pull request's): the strictest sandbox; unboxed runners refuse it")
	fs.BoolVar(&f.quiet, "q", false, "print only job results, not step logs")
	fs.BoolVar(&f.native, "native", true, nativeUsage)
	fs.StringVar(&f.cacheDir, "cache-dir", "", cacheDirUsage)
	fs.StringVar(&f.artDir, "artifacts", "", "keep artifacts (actions/upload-artifact, download-artifact) under this directory (\"\": none)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	return c.run(ctx, fs.Arg(0), f, io)
}

func (c runCmd) withDefaults() runCmd {
	if c.readFile == nil {
		c.readFile = os.ReadFile
	}
	if c.getwd == nil {
		c.getwd = os.Getwd
	}
	if c.environ == nil {
		c.environ = os.Environ
	}
	return c
}

func (c runCmd) run(ctx context.Context, file string, f runFlags, io IO) int {
	fail := func(err error) int {
		fmt.Fprintf(io.Stderr, "runbox run: %v\n", err)
		return ExitFail
	}
	src, err := c.readFile(file)
	if err != nil {
		return fail(err)
	}
	w, ds := spec.Parse(file, src)
	if len(ds) > 0 {
		fmt.Fprint(io.Stderr, ds.String())
	}
	if ds.HasErrors() {
		return ExitFail
	}
	p, err := plan.New(w, f.jobs...)
	if err != nil {
		return fail(err)
	}
	if f.dryRun {
		printPlan(io.Stdout, p)
		return ExitOK
	}
	rc, ctxs, err := c.prepare(ctx, file, src, w, f)
	if err != nil {
		return fail(err)
	}
	sink, dir, err := sinkOf(f, io)
	if err != nil {
		return fail(err)
	}
	rc.Events = sink.Event
	runner, err := newRunner(f.runner, rc)
	if err != nil {
		return fail(err)
	}
	rep := exec.Run(ctx, p, exec.Config{Runner: runner, Contexts: ctxs})
	sink.Report(rep)
	if dir != nil && dir.Err() != nil {
		return fail(fmt.Errorf("-log-dir: %w", dir.Err()))
	}
	if rep.Result != exec.Success {
		return ExitFail
	}
	return ExitOK
}

// sinkOf is the console, plus a log directory with -log-dir.
func sinkOf(f runFlags, io IO) (logs.Sink, *logs.Dir, error) {
	console := logs.NewConsole(io.Stdout, f.quiet)
	if f.logDir == "" {
		return console, nil, nil
	}
	d, err := logs.NewDir(f.logDir)
	if err != nil {
		return nil, nil, fmt.Errorf("-log-dir: %w", err)
	}
	return logs.Multi{d, console}, d, nil
}

// nativeUsage is the -native flag's help.
const nativeUsage = "replace some actions with runbox's own steps (actions/checkout: git); false: run every action as it is"

func newRunner(name string, rc RunContext) (exec.Runner, error) {
	runnersMu.RLock()
	f, ok := runners[name]
	runnersMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("-runner %q: want one of %s", name, runnerNames())
	}
	return f(rc)
}

// prepare reads secrets, inputs and vars and builds the run contexts.
func (c runCmd) prepare(ctx context.Context, file string, src []byte, w *spec.Workflow, f runFlags) (RunContext, map[string]any, error) {
	rc := RunContext{File: file, Source: src, Workdir: f.workdir, Env: envMap(c.environ()), HostEnv: envMap(c.environ()), NoNative: !f.native,
		Caches: cacheStore(f.cacheDir), Artifacts: artifactStore(f.artDir), RunID: strconv.FormatInt(time.Now().UnixNano(), 10),
		Config: f.config, Untrusted: f.untrusted}
	if rc.Workdir == "" {
		wd, err := c.getwd()
		if err != nil {
			return rc, nil, err
		}
		rc.Workdir = wd
	}
	abs, err := filepath.Abs(rc.Workdir)
	if err != nil {
		return rc, nil, err
	}
	rc.Workdir = abs
	if rc.Secrets, err = secrets.Load(ctx, c.secretSources(f, rc.Env)...); err != nil {
		return rc, nil, err
	}
	inputs, err := inputsOf(w, f.inputs)
	if err != nil {
		return rc, nil, err
	}
	vars, err := pairs("-var", f.vars)
	if err != nil {
		return rc, nil, err
	}
	ctxs := map[string]any{"inputs": inputs, "vars": toAny(vars), "github": githubContext(rc.Workdir, rc.RunID, rc.Env),
		"runbox": map[string]any{"workflow": file, "workspace": rc.Workdir}}
	return rc, ctxs, nil
}

// secretSources are the -secret-file files in order, then -secret-env.
func (c runCmd) secretSources(f runFlags, env map[string]string) []secrets.Source {
	var out []secrets.Source
	for _, p := range f.secretFiles {
		out = append(out, secrets.File{Path: p, Read: c.readFile})
	}
	return append(out, secrets.Env{Names: f.secretEnvs, Env: env})
}

// printPlan is the -dry-run output: jobs in order with what they need.
func printPlan(w io.Writer, p *plan.Plan) {
	for _, n := range p.Nodes {
		var needs []string
		for _, d := range n.Needs {
			needs = append(needs, d.ID())
		}
		line := n.ID()
		if len(needs) > 0 {
			line += " (needs " + strings.Join(needs, ", ") + ")"
		}
		if n.Job.Strategy != nil && n.Job.Strategy.Matrix != nil {
			line += " [matrix]"
		}
		fmt.Fprintln(w, line)
	}
}
