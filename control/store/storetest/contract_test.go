package storetest

import (
	"context"
	"errors"
	"runtime"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
)

func TestContractOnMemory(t *testing.T) {
	Contract(t, func(*testing.T) store.Store { return store.NewMemory() })
}

// recorder is a T that remembers whether a check failed; Fatal stops the
// check's goroutine like testing.T does.
type recorder struct{ failed bool }

func (r *recorder) Helper()               {}
func (r *recorder) Errorf(string, ...any) { r.failed = true }
func (r *recorder) Fatal(...any)          { r.failed = true; runtime.Goexit() }

func fails(f func(T, store.Store), s store.Store) bool {
	r := &recorder{}
	done := make(chan struct{})
	go func() { defer close(done); f(r, s) }()
	<-done
	return r.failed
}

// broken is a Memory with one fault switched on.
type broken struct {
	*store.Memory
	fault string
	kept  map[string]store.Run
}

func newBroken(fault string) broken {
	return broken{Memory: store.NewMemory(), fault: fault, kept: map[string]store.Run{}}
}

var errBroken = errors.New("broken")

func (b broken) CreateRun(ctx context.Context, r store.Run) error {
	err := b.Memory.CreateRun(ctx, r)
	switch {
	case b.fault == "create":
		return errBroken
	case b.fault == "dup" && errors.Is(err, store.ErrExists):
		return nil
	case b.fault == "alias":
		b.kept[r.ID] = r // shares the caller's slices and maps
	}
	return err
}

func (b broken) GetRun(ctx context.Context, id string) (store.Run, error) {
	r, err := b.Memory.GetRun(ctx, id)
	switch {
	case b.fault == "get":
		return r, errBroken
	case b.fault == "missing" && err != nil:
		return r, nil
	case b.fault == "alias":
		return b.kept[id], err
	}
	return r, err
}

func (b broken) ListRuns(ctx context.Context, f store.Filter) ([]store.Run, error) {
	if b.fault == "list" {
		return nil, errBroken
	}
	rs, err := b.Memory.ListRuns(ctx, f)
	if b.fault == "order" && len(rs) > 1 {
		rs[0], rs[1] = rs[1], rs[0]
	}
	return rs, err
}

func (b broken) UpdateRun(ctx context.Context, id string, fn func(*store.Run) error) (store.Run, error) {
	switch b.fault {
	case "update":
		return store.Run{}, errBroken
	case "swallow", "keep":
		var ferr error
		r, err := b.Memory.UpdateRun(ctx, id, func(r *store.Run) error { ferr = fn(r); return nil })
		if b.fault == "keep" && ferr != nil {
			return store.Run{}, ferr // reports the error but kept the change
		}
		return r, err
	}
	r, err := b.Memory.UpdateRun(ctx, id, fn)
	if b.fault == "update-missing" && errors.Is(err, store.ErrNotFound) {
		return r, nil
	}
	return r, err
}

func (b broken) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	if b.fault == "append" {
		return 0, errBroken
	}
	if b.fault == "honour-seq" && len(evs) == 1 && evs[0].Seq != 0 {
		return evs[0].Seq, nil
	}
	n, err := b.Memory.AppendEvents(ctx, run, evs...)
	switch {
	case b.fault == "seq":
		return n + 1, err
	case b.fault == "append-missing" && errors.Is(err, store.ErrNotFound):
		return 0, nil
	}
	return n, err
}

func (b broken) Events(ctx context.Context, run string, after int64, limit int) ([]store.Event, error) {
	evs, err := b.Memory.Events(ctx, run, after, limit)
	switch {
	case b.fault == "events":
		return nil, errBroken
	case b.fault == "events-missing" && err != nil:
		return nil, nil
	case b.fault == "negative" && after < 0:
		return nil, nil
	case b.fault == "past-end" && after >= 3:
		return []store.Event{{Seq: 99}}, err
	}
	return evs, err
}

// Every clause catches the faults it is about.
func TestClausesCatchFaults(t *testing.T) {
	for clause, faults := range map[string][]string{
		"create and get": {"create", "dup", "get", "missing"},
		"list":           {"list", "order"},
		"update":         {"create", "update", "swallow", "keep", "update-missing"},
		"events":         {"create", "events", "append", "seq", "honour-seq", "append-missing"},
		"event reads":    {"create", "append", "events", "negative", "past-end", "events-missing"},
		"isolation":      {"create", "alias"},
	} {
		for _, f := range faults {
			if !fails(checks[clause], newBroken(f)) {
				t.Errorf("%s: fault %q not caught", clause, f)
			}
		}
		if fails(checks[clause], newBroken("")) {
			t.Errorf("%s: fails on a good store", clause)
		}
	}
}

func TestWorkflowsContractOnMemory(t *testing.T) {
	WorkflowsContract(t, func(*testing.T) store.Workflows { return store.NewMemory() })
}

// brokenWF is a Memory registry with one fault switched on.
type brokenWF struct {
	*store.Memory
	fault string
}

func (b brokenWF) PutWorkflow(ctx context.Context, w store.Workflow) (bool, error) {
	switch b.fault {
	case "put":
		return false, errBroken
	case "overwrite":
		_, err := b.Memory.PutWorkflow(ctx, w)
		return true, err
	case "alias":
		created, err := b.Memory.PutWorkflow(ctx, w)
		aliased[w.Name+"@"+w.Version] = w
		return created, err
	}
	return b.Memory.PutWorkflow(ctx, w)
}

var aliased = map[string]store.Workflow{}

func (b brokenWF) GetWorkflow(ctx context.Context, name, version string) (store.Workflow, error) {
	w, err := b.Memory.GetWorkflow(ctx, name, version)
	switch {
	case b.fault == "get":
		return w, errBroken
	case b.fault == "found" && err != nil:
		return w, nil
	case b.fault == "oldest" && version == "":
		ws, _ := b.Memory.ListWorkflows(ctx, name)
		if len(ws) > 0 {
			return b.Memory.GetWorkflow(ctx, name, ws[len(ws)-1].Version)
		}
	case b.fault == "alias":
		if a, ok := aliased[name+"@"+version]; ok {
			return a, err
		}
	}
	return w, err
}

func (b brokenWF) ListWorkflows(ctx context.Context, name string) ([]store.Workflow, error) {
	ws, err := b.Memory.ListWorkflows(ctx, name)
	switch {
	case b.fault == "list":
		return nil, errBroken
	case b.fault == "list-order" && len(ws) > 1:
		ws[0], ws[1] = ws[1], ws[0]
	case b.fault == "list-source":
		for i := range ws {
			ws[i].Source = []byte("x")
		}
	}
	return ws, err
}

func wfFails(f func(T, store.Workflows), s store.Workflows) bool {
	r := &recorder{}
	done := make(chan struct{})
	go func() { defer close(done); f(r, s) }()
	<-done
	return r.failed
}

func TestWorkflowClausesCatchFaults(t *testing.T) {
	for clause, faults := range map[string][]string{
		"put and get":   {"put", "get"},
		"immutable":     {"overwrite"},
		"list":          {"list", "list-order", "list-source"},
		"wf isolation":  {"alias"},
		"wf not found":  {"found"},
		"latest of two": {"oldest", "get"},
	} {
		for _, f := range faults {
			clear(aliased)
			if !wfFails(wfChecks[clause], brokenWF{Memory: store.NewMemory(), fault: f}) {
				t.Errorf("%s: fault %q not caught", clause, f)
			}
		}
		if wfFails(wfChecks[clause], brokenWF{Memory: store.NewMemory()}) {
			t.Errorf("%s: fails on a good registry", clause)
		}
	}
}
