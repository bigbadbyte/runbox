package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/worker"
)

// EnvName names a single-run worker (-once): the runner name its pool
// registered (the runbox CI driver sets it in the sandbox).
const EnvName = "RUNBOX_NAME"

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
	name, runner, workdir, cacheDir string
	config                          string
	workers                         int
	labels                          labelList
	capacity                        sched.Resources
	once, native                    bool
	runTimeout                      time.Duration
}

// valid: a runner, at least one worker, no negative timeout; -once is one
// named worker.
func (f workerFlags) valid() bool {
	if f.runner == "" || f.workers < 1 || f.runTimeout < 0 || f.capacity.CPUs < 0 || f.capacity.MemoryMB < 0 || f.capacity.DiskMB < 0 {
		return false
	}
	return !f.once || f.name != "" && f.workers == 1
}

// labelList is a repeatable -label flag.
type labelList []string

func (l *labelList) String() string { return strings.Join(*l, ",") }
func (l *labelList) Set(s string) error {
	if s == "" {
		return errors.New("empty label")
	}
	*l = append(*l, s)
	return nil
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
	fs.StringVar(&f.config, "config", "", configUsage)
	fs.IntVar(&f.workers, "workers", 1, "runs at a time")
	fs.StringVar(&f.cacheDir, "cache-dir", "", cacheDirUsage)
	fs.Var(&f.labels, "label", "a runs-on label these workers serve (repeat it; default: any run)")
	fs.Float64Var(&f.capacity.CPUs, "cpus", 0, "the most cores a run may ask for (resources.cpus) to be leased here (0: no limit)")
	fs.Int64Var(&f.capacity.MemoryMB, "memory-mb", 0, "the most memory in MiB a run may ask for (resources.memoryMB) (0: no limit)")
	fs.Int64Var(&f.capacity.DiskMB, "disk-mb", 0, "the most disk in MiB a run may ask for (resources.diskMB) (0: no limit)")
	fs.DurationVar(&f.runTimeout, "run-timeout", 0, "stop a run that takes longer and end it timed-out (default: only its jobs' timeout-minutes)")
	fs.BoolVar(&f.native, "native", true, nativeUsage)
	fs.BoolVar(&f.once, "once", false, "run one run as exactly -name (default $"+EnvName+"), then exit: a pool's runner")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if f.once && f.name == "" {
		f.name = c.getenv(EnvName)
	}
	if fs.NArg() != 0 || !f.valid() {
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
	ws, err := newWorkers(workerSpec{runner: f.runner, workdir: f.workdir, prefix: name + "-", n: f.workers, noNative: !f.native,
		caches: cacheStore(f.cacheDir), config: f.config})
	if err != nil {
		return err
	}
	for _, w := range ws {
		w.Queue, w.Ledger, w.Artifacts, w.RunTimeout, w.Capacity = cl, cl, cl, f.runTimeout, f.capacity
		if len(f.labels) > 0 {
			w.Labels = f.labels
		}
	}
	if f.once {
		ws[0].Name = name
		return runOnce(ctx, ws[0], cl, io)
	}
	fmt.Fprintf(io.Stderr, "runbox worker: %d workers serving %s\n", len(ws), cl.Base)
	var mu sync.Mutex
	report := func(err error) { mu.Lock(); fmt.Fprintf(io.Stderr, "runbox worker: %v\n", err); mu.Unlock() }
	var wg sync.WaitGroup
	for _, w := range ws {
		wg.Add(1)
		go func() { defer wg.Done(); w.Serve(ctx, report) }()
	}
	wg.Wait()
	return nil
}

// oncePoll is how often a single-run worker asks for its run.
var oncePoll = time.Second

// runOnce waits for a run, runs it and returns; a refused lease (revoked
// or used-up runner token) ends it with that error.
func runOnce(ctx context.Context, w *worker.Worker, cl *client.Client, io IO) error {
	fmt.Fprintf(io.Stderr, "runbox worker: %s waiting for one run from %s\n", w.Name, cl.Base)
	for {
		ran, err := w.Once(ctx)
		if errors.Is(err, api.ErrForbidden) || errors.Is(err, api.ErrUnauthenticated) {
			return err
		}
		if ran {
			return err
		}
		if err != nil {
			fmt.Fprintf(io.Stderr, "runbox worker: %v\n", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(oncePoll):
		}
	}
}
