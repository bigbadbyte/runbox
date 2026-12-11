package spec

import "github.com/bigbadbyte/runbox/spec/expr"

// String is a scalar that may hold ${{ }} expressions (Expr non-nil then).
// YAML numbers and booleans are kept as their text, as GitHub does.
type String struct {
	Value string
	At    Pos
	Expr  *expr.Template
}

// Number is a number or an expression.
type Number struct {
	Value float64
	At    Pos
	Expr  *expr.Template
}

// Bool is a boolean or an expression.
type Bool struct {
	Value bool
	At    Pos
	Expr  *expr.Template
}

// Workflow is a parsed workflow file.
type Workflow struct {
	APIVersion  string // "runbox/v1" or "" (a plain GitHub file)
	Kind        string
	Name        String
	RunName     String
	On          []*Trigger
	Env         map[string]String
	Defaults    *Defaults
	Concurrency *Concurrency
	Jobs        []*Job // document order
}

// Strict reports whether the file declares itself runbox-native.
func (w *Workflow) Strict() bool { return w.APIVersion != "" }

// Job returns the job with this id, or nil.
func (w *Workflow) Job(id string) *Job {
	for _, j := range w.Jobs {
		if j.ID == id {
			return j
		}
	}
	return nil
}

// Defaults is `defaults.run`.
type Defaults struct {
	Shell            String
	WorkingDirectory String
}

// Concurrency is `concurrency`: a group, optionally cancelling runs in progress.
type Concurrency struct {
	Group            String
	CancelInProgress Bool
}

// Job is one entry of `jobs`.
type Job struct {
	ID              string
	At              Pos
	Name            String
	RunsOn          []String
	RunsOnGroup     String
	Needs           []String
	If              *String
	Env             map[string]String
	Defaults        *Defaults
	Container       *Container
	Services        map[string]*Container
	Strategy        *Strategy
	TimeoutMinutes  *Number
	ContinueOnError *Bool
	Outputs         map[string]String
	Steps           []*Step
	Concurrency     *Concurrency
	Environment     *Environment
	Uses            String            // a reusable workflow
	With            map[string]String // its inputs
	CallSecrets     map[string]String // secrets passed to it
	InheritSecrets  bool              // secrets: inherit
	Ext             JobExt
}

// JobExt holds the runbox extensions of a job.
type JobExt struct {
	Resources *Resources
	Sandbox   *Sandbox
	Volumes   []*Volume
	Caches    []*Cache
	Retry     *Retry
	Secrets   []String // nil: not declared (all secrets); declared: only these
	Queue     *Queue
}

// Environment is `environment`: the deployment environment whose
// protection rules gate the job and whose values it reads (RFC 007).
type Environment struct {
	Name String
	URL  String // shown only
}

// Container is `container` or a service.
type Container struct {
	Image       String
	Env         map[string]String
	Ports       []String
	Volumes     []String
	Options     String
	Credentials map[string]String
}

// Strategy is `strategy`.
type Strategy struct {
	Matrix      *Matrix
	FailFast    *Bool
	MaxParallel *Number
}

// Matrix is `strategy.matrix`. Expr is set when the whole matrix is an
// expression; From (runbox) is an expression yielding a list of
// combinations.
type Matrix struct {
	Dims    map[string]any // literal dimensions (JSON-shaped) or a String
	Keys    []string       // the dimension names in document order
	Include []any
	Exclude []any
	Expr    *String
	From    *String
	At      Pos
}

// Step is one entry of `steps`. Kind is the registered StepKind that
// claimed it.
type Step struct {
	At               Pos
	Kind             string
	ID               String
	Name             String
	If               *String
	Run              *String
	Shell            String
	WorkingDirectory String
	Uses             *String
	With             map[string]String
	Env              map[string]String
	TimeoutMinutes   *Number
	ContinueOnError  *Bool
	Retry            *Retry
}

// Resources (runbox) is what a job needs from the host.
type Resources struct {
	CPUs     *Number
	MemoryMB *Number
	DiskMB   *Number
}

// Sandbox (runbox) picks the isolation: a preset and optionally a backend.
type Sandbox struct {
	Preset  String
	Backend String
}

// Volume (runbox) mounts a named runbox volume.
type Volume struct {
	Name     String
	Path     String
	ReadOnly *Bool
}

// Cache (runbox) is a keyed cache restored before and saved after the job.
type Cache struct {
	Key         String
	Paths       []String
	RestoreKeys []String
}

// Retry (runbox) re-runs a failed step or job.
type Retry struct {
	Attempts *Number
	Backoff  String // a Go duration, e.g. "10s"
	On       []int  // exit codes; empty: any failure
}

// Queue (runbox) orders waiting jobs.
type Queue struct {
	Priority   *Number
	MaxWaiting *Number
}
