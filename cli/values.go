package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/bigbadbyte/runbox/control/client"
)

// valueGroup is `runbox vars` or `runbox secrets` (RFC 005 design 7).
func valueGroup(st client.Store, summary string) *Group {
	path := "runbox " + string(st)
	return NewGroup(path, summary).
		Add(valueSetCmd{st: st}).
		Add(valueListCmd{st: st}).
		Add(valueRmCmd{st: st})
}

// scopeFlag is -scope: values of one scope instead of the global ones.
func scopeFlag(fs *flag.FlagSet) *string {
	return fs.String("scope", "", "a scope's values (workflow:<name>: that workflow's runs read them over the global ones; "+
		"environment:<name>: jobs in that deployment environment read them over those)")
}

// valueSetCmd is `runbox vars|secrets set <name> [value]`. A secret's value
// never comes from an argument (other users could read the process list):
// stdin or -file. One trailing newline is dropped.
type valueSetCmd struct {
	remote
	st client.Store
}

func (valueSetCmd) Name() string { return "set" }
func (c valueSetCmd) Summary() string {
	if c.st == client.Secrets {
		return "set a secret; its value from stdin or -file (it can't be read back)"
	}
	return "set a variable; its value from the argument, stdin or -file"
}

func (c valueSetCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	cmd := "runbox " + string(c.st) + " set"
	usage := "[flags] <name> [value]"
	if c.st == client.Secrets {
		usage = "[flags] <name> < value"
	}
	fs := flags(cmd, usage, io)
	rf := c.flags(fs)
	scope := scopeFlag(fs)
	file := fs.String("file", "", "read the value from this file")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	maxArgs := 2
	if c.st == client.Secrets || *file != "" {
		maxArgs = 1
	}
	if fs.NArg() < 1 || fs.NArg() > maxArgs {
		fs.Usage()
		return ExitUsage
	}
	value, err := c.value(fs.Args(), *file, io.Stdin)
	if err != nil {
		return failWith(io, cmd, err)
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	if err := cl.SetValue(ctx, client.Values{Store: c.st, Scope: *scope}, fs.Arg(0), value); err != nil {
		return failWith(io, cmd, err)
	}
	return ExitOK
}

func (c valueSetCmd) value(args []string, file string, stdin io.Reader) (string, error) {
	if len(args) == 2 {
		return args[1], nil
	}
	var b []byte
	var err error
	if file != "" {
		b, err = c.readFile(file)
	} else if stdin != nil {
		b, err = io.ReadAll(stdin)
	}
	if err != nil {
		return "", err
	}
	s := strings.TrimSuffix(string(b), "\n")
	return strings.TrimSuffix(s, "\r"), nil
}

// valueListCmd is `runbox vars|secrets list`: variables with values,
// secrets by name only.
type valueListCmd struct {
	remote
	st client.Store
}

func (valueListCmd) Name() string { return "list" }
func (c valueListCmd) Summary() string {
	if c.st == client.Secrets {
		return "list the secrets' names"
	}
	return "list the variables: NAME=value lines"
}

func (c valueListCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	cmd := "runbox " + string(c.st) + " list"
	fs := flags(cmd, "[flags]", io)
	rf := c.flags(fs)
	scope := scopeFlag(fs)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	if c.st == client.Secrets {
		names, err := cl.SecretNames(ctx, *scope)
		if err != nil {
			return failWith(io, cmd, err)
		}
		for _, n := range names {
			fmt.Fprintln(io.Stdout, n)
		}
		return ExitOK
	}
	vars, err := cl.Vars(ctx, *scope)
	if err != nil {
		return failWith(io, cmd, err)
	}
	printVars(io.Stdout, vars)
	return ExitOK
}

func printVars(w io.Writer, vars map[string]string) {
	names := make([]string, 0, len(vars))
	for n := range vars {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "%s=%s\n", n, vars[n])
	}
}

// valueRmCmd is `runbox vars|secrets rm <name>...`.
type valueRmCmd struct {
	remote
	st client.Store
}

func (valueRmCmd) Name() string    { return "rm" }
func (valueRmCmd) Summary() string { return "delete by name (unknown names are no error)" }
func (c valueRmCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	cmd := "runbox " + string(c.st) + " rm"
	fs := flags(cmd, "[flags] <name>...", io)
	rf := c.flags(fs)
	scope := scopeFlag(fs)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	for _, n := range fs.Args() {
		if err := cl.DeleteValue(ctx, client.Values{Store: c.st, Scope: *scope}, n); err != nil {
			return failWith(io, cmd, err)
		}
	}
	return ExitOK
}
