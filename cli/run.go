package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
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
	Env     map[string]string // the caller's environment
	Events  func(instance string, e agent.Event)
}

var (
	runnersMu sync.RWMutex
	runners   = map[string]RunnerFactory{}
)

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
	jobs, inputs, vars, secretFiles multiFlag
	runner, workdir                 string
	dryRun, quiet                   bool
}

func (c runCmd) Run(ctx context.Context, args []string, io IO) int {
	c = c.withDefaults()
	fs := flags("runbox run", "[flags] <workflow.yml>", io)
	var f runFlags
	fs.Var(&f.jobs, "job", "run only this job and what it needs (repeatable)")
	fs.Var(&f.inputs, "input", "an input, name=value (repeatable)")
	fs.Var(&f.vars, "var", "a configuration variable, name=value (repeatable)")
	fs.Var(&f.secretFiles, "secret-file", "a file of NAME=value secret lines (repeatable)")
	fs.StringVar(&f.runner, "runner", "", "where jobs run: "+runnerNames()+" (required unless -dry-run)")
	fs.StringVar(&f.workdir, "workdir", "", "the workspace (default: the current directory)")
	fs.BoolVar(&f.dryRun, "dry-run", false, "print the plan and exit")
	fs.BoolVar(&f.quiet, "q", false, "print only job results, not step logs")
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
	rc, ctxs, err := c.prepare(file, src, w, f)
	if err != nil {
		return fail(err)
	}
	out := newPrinter(io.Stdout, f.quiet)
	rc.Events = out.event
	runner, err := newRunner(f.runner, rc)
	if err != nil {
		return fail(err)
	}
	rep := exec.Run(ctx, p, exec.Config{Runner: runner, Contexts: ctxs})
	out.report(rep)
	if rep.Result != exec.Success {
		return ExitFail
	}
	return ExitOK
}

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
func (c runCmd) prepare(file string, src []byte, w *spec.Workflow, f runFlags) (RunContext, map[string]any, error) {
	rc := RunContext{File: file, Source: src, Workdir: f.workdir, Secrets: map[string]string{}, Env: envMap(c.environ())}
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
	for _, sf := range f.secretFiles {
		if err := c.readSecrets(sf, rc.Secrets); err != nil {
			return rc, nil, err
		}
	}
	inputs, err := inputsOf(w, f.inputs)
	if err != nil {
		return rc, nil, err
	}
	vars, err := pairs("-var", f.vars)
	if err != nil {
		return rc, nil, err
	}
	ctxs := map[string]any{"inputs": inputs, "vars": toAny(vars), "github": githubContext(rc.Workdir, rc.Env),
		"runbox": map[string]any{"workflow": file, "workspace": rc.Workdir}}
	return rc, ctxs, nil
}

func (c runCmd) readSecrets(file string, into map[string]string) error {
	b, err := c.readFile(file)
	if err != nil {
		return fmt.Errorf("-secret-file: %w", err)
	}
	for i, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		k, v, ok := strings.Cut(l, "=")
		if !ok || k == "" {
			return fmt.Errorf("-secret-file %s:%d: want NAME=value", file, i+1)
		}
		into[k] = v
	}
	return nil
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
