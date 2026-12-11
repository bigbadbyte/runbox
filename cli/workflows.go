package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
)

// workflowGroup is `runbox workflows` (RFC 009 slice 4): the server's
// workflow registry. A version is the source's SHA-256 and never changes.
func workflowGroup(r remote) *Group {
	return NewGroup("runbox workflows", "The workflow registry on a runbox server: named, versioned workflows (submit -registered).").
		Add(wfPushCmd{r}).
		Add(wfListCmd{r}).
		Add(wfShowCmd{r})
}

// stem is a workflow file's name without directory and extension.
func stem(file string) string {
	return strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
}

// printJSON prints v indented.
func printJSON(io IO, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintf(io.Stdout, "%s\n", b)
}

// wfPushCmd is `runbox workflows push`.
type wfPushCmd struct{ remote }

func (wfPushCmd) Name() string { return "push" }
func (wfPushCmd) Summary() string {
	return "store a workflow file as a version; print the version and new or exists"
}

func (c wfPushCmd) Run(ctx context.Context, args []string, io IO) int {
	const cmd = "runbox workflows push"
	c.remote = c.withDefaults()
	fs := flags(cmd, "[flags] <workflow.yml>", io)
	rf := c.flags(fs)
	name := fs.String("name", "", "the workflow's name (default: the file name without extension)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	src, err := c.readFile(fs.Arg(0))
	if err != nil {
		return failWith(io, cmd, err)
	}
	if *name == "" {
		*name = stem(fs.Arg(0))
	}
	wf, err := cl.PushWorkflow(ctx, *name, string(src))
	if err != nil {
		return failWith(io, cmd, err)
	}
	state := "exists"
	if wf.New {
		state = "new"
	}
	fmt.Fprintf(io.Stdout, "%s  %s\n", wf.Version, state)
	return ExitOK
}

// wfListCmd is `runbox workflows list`.
type wfListCmd struct{ remote }

func (wfListCmd) Name() string    { return "list" }
func (wfListCmd) Summary() string { return "list workflow versions, newest first (one name, or all)" }

func (c wfListCmd) Run(ctx context.Context, args []string, io IO) int {
	const cmd = "runbox workflows list"
	c.remote = c.withDefaults()
	fs := flags(cmd, "[flags] [name]", io)
	rf := c.flags(fs)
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
		return failWith(io, cmd, err)
	}
	ws, err := cl.Workflows(ctx, fs.Arg(0))
	if err != nil {
		return failWith(io, cmd, err)
	}
	if *asJSON {
		printJSON(io, ws)
		return ExitOK
	}
	for _, w := range ws {
		fmt.Fprintf(io.Stdout, "%s  %s  %s\n", w.Name, w.Version, w.Created.UTC().Format("2006-01-02T15:04:05Z"))
	}
	return ExitOK
}

// wfShowCmd is `runbox workflows show`.
type wfShowCmd struct{ remote }

func (wfShowCmd) Name() string    { return "show" }
func (wfShowCmd) Summary() string { return "print a workflow version's source (default: the newest)" }

func (c wfShowCmd) Run(ctx context.Context, args []string, io IO) int {
	const cmd = "runbox workflows show"
	c.remote = c.withDefaults()
	fs := flags(cmd, "[flags] <name>", io)
	rf := c.flags(fs)
	version := fs.String("version", "", "the version (default: the newest)")
	asJSON := fs.Bool("json", false, "print JSON (name, version, created, source)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	wf, err := cl.Workflow(ctx, fs.Arg(0), *version)
	if err != nil {
		return failWith(io, cmd, err)
	}
	if *asJSON {
		printJSON(io, wf)
		return ExitOK
	}
	fmt.Fprint(io.Stdout, wf.Source)
	return ExitOK
}
