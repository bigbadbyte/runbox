// Package store is the control plane's state (RFC 005 design 5, 6): runs
// with their jobs, and an append-only event log per run (step progress,
// log lines). Store is the port; Memory is for tests and short-lived
// servers; control/store/sqlite is the server's default. States move only
// along the Transitions table.
package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
)

var (
	ErrNotFound   = errors.New("store: not found")
	ErrExists     = errors.New("store: already exists")
	ErrTransition = errors.New("store: state change not allowed")
)

// State of a run or a job.
type State string

const (
	Queued    State = "queued"
	Waiting   State = "waiting" // a run held for an environment's reviewers (RFC 007)
	Assigned  State = "assigned"
	Running   State = "running"
	Succeeded State = "succeeded"
	Failed    State = "failed"
	Cancelled State = "cancelled"
	TimedOut  State = "timed-out"
	Skipped   State = "skipped" // a job whose if: was false or whose needs failed
)

// Transitions lists where each state may go (add a state: add its row).
// Assigned → Queued is a lost worker's job going back to the queue.
var Transitions = map[State][]State{
	Waiting:  {Queued, Cancelled, Failed},
	Queued:   {Assigned, Cancelled, Skipped},
	Assigned: {Running, Queued, Cancelled},
	Running:  {Succeeded, Failed, Cancelled, TimedOut, Queued},
}

// Final reports whether s ends a run or job.
func (s State) Final() bool { _, more := Transitions[s]; return !more }

// Move checks a state change.
func Move(from, to State) error {
	for _, s := range Transitions[from] {
		if s == to {
			return nil
		}
	}
	return fmt.Errorf("%w: %s → %s", ErrTransition, from, to)
}

// Job is one job instance of a run.
type Job struct {
	Name     string
	State    State
	Worker   string
	Started  time.Time
	Finished time.Time
	Steps    int // total steps
	Done     int // finished steps (progress = Done/Steps)
	// Environment is the deployment environment the job runs in ("": none),
	// its name worked out when the run was queued. Refused says why the
	// environment's rules don't let this run use it (the job fails
	// without running; "": allowed).
	Environment string
	Refused     string
}

// Run is one submitted workflow.
type Run struct {
	ID       string
	Workflow string // registry name or file
	Version  string // content hash
	Source   []byte // the workflow text the worker runs
	Inputs   map[string]any
	State    State
	Created  time.Time
	Finished time.Time
	Jobs     []Job
	// Queueing, kept so a restarted server can queue unfinished runs again.
	Priority         int
	Group            string // concurrency group ("": none)
	CancelInProgress bool
	Labels           []string // runs-on labels a worker needs
	// Needs is the most any of its jobs asks of a host (resources:).
	Needs   sched.Resources
	RerunOf string // the run this one re-runs ("": a fresh submit)
	// Event is what started the run (github.event_name; "": workflow_dispatch).
	Event string
	// Untrusted runs (fork pull requests) get no secrets.
	Untrusted bool
	// Payload is a JSON object merged into the github context (a trigger's
	// event, ref, sha; nil: none).
	Payload []byte
}

// Event is one entry of a run's log; Seq is assigned by the store (1, 2, …).
type Event struct {
	Seq  int64
	At   time.Time
	Job  string
	Type string // agent/v1 event type, or a control event ("state")
	Data []byte // JSON
}

// Filter selects runs; zero fields match all. Newest first.
type Filter struct {
	Workflow string
	State    State
	Limit    int
}

// Workflow is one version of a registered workflow (RFC 009 slice 4).
// Versions are content hashes: once stored, a version never changes.
type Workflow struct {
	Name    string
	Version string
	Source  []byte // nil in lists
	Created time.Time
}

// Workflows is the workflow registry port.
type Workflows interface {
	// PutWorkflow stores a version; created is false when it was already
	// stored (and is left as it was).
	PutWorkflow(ctx context.Context, w Workflow) (created bool, err error)
	// GetWorkflow returns a version, or the newest with version "".
	GetWorkflow(ctx context.Context, name, version string) (Workflow, error)
	// ListWorkflows lists versions without sources, newest first; name ""
	// lists every workflow's.
	ListWorkflows(ctx context.Context, name string) ([]Workflow, error)
}

// Logs is the run-log port (RFC 009 slice 7): each run's events, in
// order. A Store keeps logs too; control/logs keeps them in files, so the
// store holds only state.
type Logs interface {
	// AppendEvents stores events of a run and returns the last Seq.
	AppendEvents(ctx context.Context, run string, evs ...Event) (int64, error)
	// Events returns up to limit events with Seq > after (limit ≤ 0: all).
	Events(ctx context.Context, run string, after int64, limit int) ([]Event, error)
}

// Store is the state port.
type Store interface {
	CreateRun(ctx context.Context, r Run) error
	GetRun(ctx context.Context, id string) (Run, error)
	ListRuns(ctx context.Context, f Filter) ([]Run, error)
	// UpdateRun applies fn to the stored run atomically; fn's error aborts.
	UpdateRun(ctx context.Context, id string, fn func(*Run) error) (Run, error)
	Logs
}
