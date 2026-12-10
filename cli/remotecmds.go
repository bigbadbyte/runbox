package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
)

// submitCmd is `runbox submit`.
type submitCmd struct{ remote }

func (submitCmd) Name() string { return "submit" }
func (submitCmd) Summary() string {
	return "submit a workflow run to a runbox server; print its id (-f: follow it, exit 0 if it succeeded)"
}

type submitFlags struct {
	jobs, inputs multiFlag
	name         string
	priority     int
	follow       bool
}

func (c submitCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	fs := flags("runbox submit", "[flags] <workflow.yml>", io)
	rf := c.flags(fs)
	var f submitFlags
	fs.Var(&f.jobs, "job", "run only this job and what it needs (repeatable)")
	fs.Var(&f.inputs, "input", "an input, name=value (repeatable)")
	fs.StringVar(&f.name, "name", "", "the run list's workflow name (default: the file name without extension)")
	fs.IntVar(&f.priority, "priority", 0, "queue priority (higher runs first)")
	fs.BoolVar(&f.follow, "f", false, "follow the run's log until it ends")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, req, err := c.request(fs.Arg(0), rf, f)
	if err != nil {
		return failWith(io, "runbox submit", err)
	}
	run, err := cl.Submit(ctx, req)
	if err != nil {
		return failWith(io, "runbox submit", err)
	}
	fmt.Fprintln(io.Stdout, run.ID)
	if !f.follow {
		return ExitOK
	}
	return follow(ctx, cl, run.ID, false, io)
}

func (c submitCmd) request(file string, rf *remoteFlags, f submitFlags) (*client.Client, api.SubmitRequest, error) {
	cl, err := c.client(rf)
	if err != nil {
		return nil, api.SubmitRequest{}, err
	}
	src, err := c.readFile(file)
	if err != nil {
		return nil, api.SubmitRequest{}, err
	}
	inputs, err := pairs("-input", f.inputs)
	if err != nil {
		return nil, api.SubmitRequest{}, err
	}
	name := f.name
	if name == "" {
		name = strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	}
	return cl, api.SubmitRequest{Workflow: name, Source: string(src), Inputs: inputs, Jobs: f.jobs, Priority: f.priority}, nil
}

// follow prints a run's events until it ends; the exit code is the run's.
func follow(ctx context.Context, cl *client.Client, id string, asJSON bool, io IO) int {
	if _, err := cl.Follow(ctx, id, 0, func(e api.EventJSON) { printEvent(io.Stdout, e, asJSON) }); err != nil {
		return failWith(io, "runbox logs", err)
	}
	run, err := cl.Run(ctx, id)
	if err != nil {
		return failWith(io, "runbox logs", err)
	}
	return exitOf(run.State)
}

// logsCmd is `runbox logs`.
type logsCmd struct{ remote }

func (logsCmd) Name() string { return "logs" }
func (logsCmd) Summary() string {
	return "print a run's log (-f: follow it until it ends, exit 0 if it succeeded)"
}

func (c logsCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	fs := flags("runbox logs", "[flags] <run-id>", io)
	rf := c.flags(fs)
	followFlag := fs.Bool("f", false, "follow the log until the run ends")
	asJSON := fs.Bool("json", false, "print the raw events, one JSON object per line")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, "runbox logs", err)
	}
	if *followFlag {
		return follow(ctx, cl, fs.Arg(0), *asJSON, io)
	}
	for after := int64(0); ; {
		page, err := cl.Events(ctx, fs.Arg(0), after)
		if err != nil {
			return failWith(io, "runbox logs", err)
		}
		for _, e := range page.Events {
			printEvent(io.Stdout, e, *asJSON)
		}
		if page.Next == after {
			return ExitOK
		}
		after = page.Next
	}
}

// runsCmd is `runbox runs`.
type runsCmd struct{ remote }

func (runsCmd) Name() string { return "runs" }
func (runsCmd) Summary() string {
	return "list a runbox server's runs, newest first; with an id, show that run"
}

func (c runsCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	fs := flags("runbox runs", "[flags] [<run-id>]", io)
	rf := c.flags(fs)
	workflow := fs.String("workflow", "", "only runs of this workflow")
	state := fs.String("state", "", "only runs in this state (queued, running, succeeded, …)")
	limit := fs.Int("limit", 20, "at most this many runs (0: all)")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() > 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, "runbox runs", err)
	}
	var runs []api.RunJSON
	if fs.NArg() == 1 {
		var r api.RunJSON
		r, err = cl.Run(ctx, fs.Arg(0))
		runs = []api.RunJSON{r}
	} else {
		runs, err = cl.Runs(ctx, *workflow, *state, *limit)
	}
	if err != nil {
		return failWith(io, "runbox runs", err)
	}
	printRuns(io, runs, *asJSON)
	return ExitOK
}

func printRuns(io IO, runs []api.RunJSON, asJSON bool) {
	if asJSON {
		b, _ := json.MarshalIndent(runs, "", "  ")
		fmt.Fprintf(io.Stdout, "%s\n", b)
		return
	}
	for _, r := range runs {
		printRun(io.Stdout, r)
	}
}

// cancelCmd is `runbox cancel`.
type cancelCmd struct{ remote }

func (cancelCmd) Name() string    { return "cancel" }
func (cancelCmd) Summary() string { return "cancel a run on a runbox server" }

func (c cancelCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	fs := flags("runbox cancel", "[flags] <run-id>", io)
	rf := c.flags(fs)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, "runbox cancel", err)
	}
	run, err := cl.Cancel(ctx, fs.Arg(0))
	if err != nil {
		return failWith(io, "runbox cancel", err)
	}
	printRun(io.Stdout, run)
	return ExitOK
}

// rerunCmd is `runbox rerun`.
type rerunCmd struct{ remote }

func (rerunCmd) Name() string    { return "rerun" }
func (rerunCmd) Summary() string { return "re-run a finished run on a runbox server (as a new run)" }

func (c rerunCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	fs := flags("runbox rerun", "[flags] <run-id>", io)
	rf := c.flags(fs)
	failed := fs.Bool("failed", false, "only the jobs that didn't succeed (and the jobs they need)")
	asJSON := fs.Bool("json", false, "print JSON")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, "runbox rerun", err)
	}
	run, err := cl.Rerun(ctx, fs.Arg(0), *failed)
	if err != nil {
		return failWith(io, "runbox rerun", err)
	}
	if *asJSON {
		b, _ := json.MarshalIndent(run, "", "  ")
		fmt.Fprintf(io.Stdout, "%s\n", b)
		return ExitOK
	}
	printRun(io.Stdout, run)
	return ExitOK
}
