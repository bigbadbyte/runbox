package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
)

// artifactGroup is `runbox artifacts` (RFC 009 slice 7): a run's
// artifacts on a runbox server.
func artifactGroup(r remote) *Group {
	return NewGroup("runbox artifacts", "A run's artifacts on a runbox server (its workers store them).").
		Add(artListCmd{r}).
		Add(artGetCmd{r})
}

// artListCmd is `runbox artifacts list`.
type artListCmd struct{ remote }

func (artListCmd) Name() string    { return "list" }
func (artListCmd) Summary() string { return "print a run's artifact names, one per line" }

func (c artListCmd) Run(ctx context.Context, args []string, io IO) int {
	const cmd = "runbox artifacts list"
	c.remote = c.withDefaults()
	fs := flags(cmd, "[flags] <run-id>", io)
	rf := c.flags(fs)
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
		return failWith(io, cmd, err)
	}
	names, err := cl.Artifacts(ctx, fs.Arg(0))
	if err != nil {
		return failWith(io, cmd, err)
	}
	if *asJSON {
		printJSON(io, names)
		return ExitOK
	}
	for _, n := range names {
		fmt.Fprintln(io.Stdout, n)
	}
	return ExitOK
}

// artGetCmd is `runbox artifacts get`.
type artGetCmd struct{ remote }

func (artGetCmd) Name() string    { return "get" }
func (artGetCmd) Summary() string { return "download a run's artifact to stdout (-o: to a new file)" }

func (c artGetCmd) Run(ctx context.Context, args []string, io IO) int {
	const cmd = "runbox artifacts get"
	c.remote = c.withDefaults()
	fs := flags(cmd, "[flags] <run-id> <name>", io)
	rf := c.flags(fs)
	out := fs.String("o", "", "write to this file (it must not exist yet)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return ExitUsage
	}
	cl, err := c.client(rf)
	if err != nil {
		return failWith(io, cmd, err)
	}
	rc, err := cl.Artifact(ctx, fs.Arg(0), fs.Arg(1))
	if err != nil {
		return failWith(io, cmd, err)
	}
	defer rc.Close()
	if err := copyTo(*out, io.Stdout, rc); err != nil {
		return failWith(io, cmd, err)
	}
	return ExitOK
}

// copyTo copies r to the file path ("": to stdout).
func copyTo(path string, stdout io.Writer, r io.Reader) error {
	if path == "" {
		_, err := io.Copy(stdout, r)
		return err
	}
	w, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(w, r)
	return errors.Join(err, w.Close())
}
