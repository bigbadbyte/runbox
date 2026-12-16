// Package cli is the runbox command line: a tree of commands, each a type
// registered by name (RFC 003, RFC 004). Adding a command is a new type plus
// a registration; nothing dispatches on names in a switch.
package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"sort"
	"strings"
)

// IO is what a command reads and writes.
type IO struct {
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Exit codes.
const (
	ExitOK    = 0
	ExitFail  = 1 // the command ran and found problems
	ExitUsage = 2 // bad arguments
)

// Command is one runbox command.
type Command interface {
	Name() string
	Summary() string
	Run(ctx context.Context, args []string, io IO) int
}

// Group is a command made of named subcommands (`runbox spec ...`).
// Its path (e.g. "runbox spec") is for usage text; the last word is its name.
type Group struct {
	path, summary string
	cmds          map[string]Command
}

// NewGroup returns an empty group.
func NewGroup(path, summary string) *Group {
	return &Group{path: path, summary: summary, cmds: map[string]Command{}}
}

// Name implements Command.
func (g *Group) Name() string { return g.path[strings.LastIndexByte(g.path, ' ')+1:] }

// Summary implements Command.
func (g *Group) Summary() string { return g.summary }

// Add registers a subcommand; a duplicate name panics.
func (g *Group) Add(c Command) *Group {
	if _, dup := g.cmds[c.Name()]; dup {
		panic("cli: duplicate command " + g.path + " " + c.Name())
	}
	g.cmds[c.Name()] = c
	return g
}

// Run implements Command: it runs the named subcommand.
func (g *Group) Run(ctx context.Context, args []string, io IO) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "-help" || args[0] == "--help" || args[0] == "help" {
		g.usage(io.Stdout)
		if len(args) == 0 {
			return ExitUsage
		}
		return ExitOK
	}
	name := args[0]
	if name == "-version" || name == "--version" {
		name = "version"
	}
	c, ok := g.cmds[name]
	if !ok {
		fmt.Fprintf(io.Stderr, "%s: unknown command %q\n", g.path, args[0])
		g.usage(io.Stderr)
		return ExitUsage
	}
	return c.Run(ctx, args[1:], io)
}

func (g *Group) usage(w io.Writer) {
	fmt.Fprintf(w, "usage: %s <command> [arguments]\n\n%s\n\ncommands:\n", g.path, g.summary)
	names := make([]string, 0, len(g.cmds))
	for n := range g.cmds {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Fprintf(w, "  %-10s %s\n", n, g.cmds[n].Summary())
	}
}

// flags returns a FlagSet that reports to io.Stderr and does not exit.
func flags(name, args string, io IO) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Stderr)
	fs.Usage = func() {
		fmt.Fprintf(io.Stderr, "usage: %s %s\n", name, strings.TrimSpace(args))
		fs.PrintDefaults()
	}
	return fs
}

// parse parses flags; it returns an exit code and false when the command
// should stop (help or bad flags).
func parse(fs *flag.FlagSet, args []string) (int, bool) {
	if err := fs.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return ExitOK, false
		}
		return ExitUsage, false
	}
	return ExitOK, true
}
