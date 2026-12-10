package cli

import (
	"context"
	"fmt"
	"os"
	"sync"
)

// workerCmd is `runbox worker`: workers on this host that lease runs from a
// runbox server over its API (a token with the workers:run scope) and run
// them with a local runner.
type workerCmd struct {
	remote
	hostname func() (string, error)
}

func (workerCmd) Name() string { return "worker" }
func (workerCmd) Summary() string {
	return "run a runbox server's queued runs on this host (token scope workers:run)"
}

type workerFlags struct {
	name, runner, workdir string
	workers               int
}

func (c workerCmd) Run(ctx context.Context, args []string, io IO) int {
	c.remote = c.withDefaults()
	if c.hostname == nil {
		c.hostname = os.Hostname
	}
	fs := flags("runbox worker", "[flags]", io)
	rf := c.flags(fs)
	var f workerFlags
	fs.StringVar(&f.name, "name", "", "the workers' name prefix (default: the host name)")
	fs.StringVar(&f.runner, "runner", "", "where jobs run: "+runnerNames()+" (required)")
	fs.StringVar(&f.workdir, "workdir", "", "where run workspaces go (default: the system temp directory)")
	fs.IntVar(&f.workers, "workers", 1, "runs at a time")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || f.runner == "" || f.workers < 1 {
		fs.Usage()
		return ExitUsage
	}
	if err := c.serve(ctx, rf, f, io); err != nil {
		return failWith(io, "runbox worker", err)
	}
	return ExitOK
}

// serve runs the workers until ctx is done (their runs stop; the server
// gives them to other workers when the leases run out).
func (c workerCmd) serve(ctx context.Context, rf *remoteFlags, f workerFlags, io IO) error {
	cl, err := c.client(rf)
	if err != nil {
		return err
	}
	name := f.name
	if name == "" {
		if name, err = c.hostname(); err != nil {
			return err
		}
	}
	ws, err := newWorkers(f.runner, f.workdir, name+"-", f.workers)
	if err != nil {
		return err
	}
	fmt.Fprintf(io.Stderr, "runbox worker: %d workers serving %s\n", len(ws), cl.Base)
	var mu sync.Mutex
	report := func(err error) { mu.Lock(); fmt.Fprintf(io.Stderr, "runbox worker: %v\n", err); mu.Unlock() }
	var wg sync.WaitGroup
	for _, w := range ws {
		w.Queue, w.Ledger = cl, cl
		wg.Add(1)
		go func() { defer wg.Done(); w.Serve(ctx, report) }()
	}
	wg.Wait()
	return nil
}
