package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/spec"
)

// Root returns the runbox command tree.
func Root() *Group {
	return NewGroup("runbox", "runbox runs CI jobs in sandboxes.").
		Add(NewGroup("runbox spec", "Workflow files: check them, print their JSON Schema.").
			Add(validateCmd{readFile: os.ReadFile}).
			Add(schemaCmd{})).
		Add(runCmd{}).
		Add(submitCmd{}).
		Add(runsCmd{}).
		Add(logsCmd{}).
		Add(cancelCmd(remote{})).
		Add(approveCmd(remote{})).
		Add(rejectCmd(remote{})).
		Add(rerunCmd{}).
		Add(workflowGroup(remote{})).
		Add(artifactGroup(remote{})).
		Add(adminGroup(remote{})).
		Add(workerCmd{}).
		Add(versionCmd{}).
		Add(valueGroup(client.Vars, "Variables on a runbox server: plain, readable (vars.NAME in workflows).")).
		Add(valueGroup(client.Secrets, "Secrets on a runbox server: write-only, sealed at rest (secrets.NAME in workflows).")).
		Add(NewGroup("runbox server", "The control plane: API and workers (RFC 005).").
			Add(serverCmd{}).
			Add(tokenCmd{}).
			Add(keyCmd{}))
}

// validateCmd is `runbox spec validate [-json] [-werror] <file>...`.
type validateCmd struct {
	readFile func(string) ([]byte, error)
}

func (validateCmd) Name() string { return "validate" }
func (validateCmd) Summary() string {
	return "check workflow files; print file:line:col diagnostics"
}

// jsonDiag is a diagnostic in -json output.
type jsonDiag struct {
	File     string `json:"file"`
	Line     int    `json:"line"`
	Col      int    `json:"col"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

func (c validateCmd) Run(_ context.Context, args []string, io IO) int {
	if c.readFile == nil {
		c.readFile = os.ReadFile
	}
	fs := flags("runbox spec validate", "[-json] [-werror] <file>... (- reads stdin)", io)
	asJSON := fs.Bool("json", false, "print diagnostics as a JSON array")
	werror := fs.Bool("werror", false, "fail on warnings too")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return ExitUsage
	}
	var all spec.Diagnostics
	for _, f := range fs.Args() {
		src, err := c.read(f, io.Stdin)
		if err != nil {
			fmt.Fprintf(io.Stderr, "runbox spec validate: %v\n", err)
			return ExitFail
		}
		_, ds := spec.Parse(f, src)
		all = append(all, ds...)
	}
	if err := report(io.Stdout, all, *asJSON); err != nil {
		fmt.Fprintf(io.Stderr, "runbox spec validate: %v\n", err)
		return ExitFail
	}
	if all.HasErrors() || *werror && len(all) > 0 {
		return ExitFail
	}
	return ExitOK
}

func (c validateCmd) read(name string, stdin io.Reader) ([]byte, error) {
	if name == "-" {
		return io.ReadAll(stdin)
	}
	return c.readFile(name)
}

func report(w io.Writer, ds spec.Diagnostics, asJSON bool) error {
	if !asJSON {
		for _, d := range ds {
			if _, err := fmt.Fprintln(w, d); err != nil {
				return err
			}
		}
		return nil
	}
	out := make([]jsonDiag, 0, len(ds))
	for _, d := range ds {
		out = append(out, jsonDiag{File: d.File, Line: d.Pos.Line, Col: d.Pos.Col, Severity: d.Severity.String(), Message: d.Msg})
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(out)
}

// schemaCmd is `runbox spec schema`.
type schemaCmd struct{}

func (schemaCmd) Name() string    { return "schema" }
func (schemaCmd) Summary() string { return "print the workflow JSON Schema" }

func (schemaCmd) Run(_ context.Context, args []string, io IO) int {
	fs := flags("runbox spec schema", "", io)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return ExitUsage
	}
	if _, err := io.Stdout.Write(spec.Schema()); err != nil {
		fmt.Fprintf(io.Stderr, "runbox spec schema: %v\n", err)
		return ExitFail
	}
	return ExitOK
}
