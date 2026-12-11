package storetest

import (
	"errors"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

// WorkflowsContract runs the registry suite; open returns a new, empty
// registry per subtest.
func WorkflowsContract(t *testing.T, open func(t *testing.T) store.Workflows) {
	for name, f := range wfChecks {
		t.Run(name, func(t *testing.T) { f(t, open(t)) })
	}
}

// wfChecks are the registry contract's clauses.
var wfChecks = map[string]func(T, store.Workflows){
	"put and get":   putGet,
	"immutable":     immutable,
	"list":          listWorkflows,
	"wf isolation":  wfIsolation,
	"wf not found":  wfNotFound,
	"latest of two": latest,
}

func wfAt(name, version, src string, sec int64) store.Workflow {
	return store.Workflow{Name: name, Version: version, Source: []byte(src), Created: t0.Add(time.Duration(sec) * time.Second)}
}

func putGet(t T, s store.Workflows) {
	t.Helper()
	if created, err := s.PutWorkflow(ctx, wfAt("ci", "v1", "a", 0)); err != nil || !created {
		t.Fatal("put:", created, err)
	}
	w, err := s.GetWorkflow(ctx, "ci", "v1")
	if err != nil || w.Name != "ci" || w.Version != "v1" || string(w.Source) != "a" || !w.Created.Equal(t0) {
		t.Fatal("get:", w, err)
	}
}

// A version, once stored, never changes: putting it again is a no-op.
func immutable(t T, s store.Workflows) {
	t.Helper()
	_, _ = s.PutWorkflow(ctx, wfAt("ci", "v1", "a", 0))
	if created, err := s.PutWorkflow(ctx, wfAt("ci", "v1", "b", 5)); err != nil || created {
		t.Fatal("re-put:", created, err)
	}
	if w, _ := s.GetWorkflow(ctx, "ci", "v1"); string(w.Source) != "a" || !w.Created.Equal(t0) {
		t.Fatal("changed:", w)
	}
}

// List: newest first, one name or all, without sources.
func listWorkflows(t T, s store.Workflows) {
	t.Helper()
	_, _ = s.PutWorkflow(ctx, wfAt("ci", "v1", "a", 0))
	_, _ = s.PutWorkflow(ctx, wfAt("ci", "v2", "b", 2))
	_, _ = s.PutWorkflow(ctx, wfAt("cd", "v3", "c", 1))
	ws, err := s.ListWorkflows(ctx, "ci")
	if err != nil || len(ws) != 2 || ws[0].Version != "v2" || ws[1].Version != "v1" || ws[0].Source != nil {
		t.Fatal("list ci:", ws, err)
	}
	if ws, err := s.ListWorkflows(ctx, ""); err != nil || len(ws) != 3 || ws[1].Version != "v3" {
		t.Fatal("list all:", ws, err)
	}
	if ws, err := s.ListWorkflows(ctx, "zz"); err != nil || len(ws) != 0 {
		t.Fatal("list none:", ws, err)
	}
}

// Version "" is the newest.
func latest(t T, s store.Workflows) {
	t.Helper()
	_, _ = s.PutWorkflow(ctx, wfAt("ci", "v2", "b", 2))
	_, _ = s.PutWorkflow(ctx, wfAt("ci", "v1", "a", 0))
	if w, err := s.GetWorkflow(ctx, "ci", ""); err != nil || w.Version != "v2" || string(w.Source) != "b" {
		t.Fatal("latest:", w, err)
	}
}

func wfNotFound(t T, s store.Workflows) {
	t.Helper()
	_, _ = s.PutWorkflow(ctx, wfAt("ci", "v1", "a", 0))
	for _, nv := range [][2]string{{"ci", "v9"}, {"zz", ""}, {"zz", "v1"}} {
		if _, err := s.GetWorkflow(ctx, nv[0], nv[1]); !errors.Is(err, store.ErrNotFound) {
			t.Fatal("not found:", nv, err)
		}
	}
}

// The caller's source buffer and a returned one are copies.
func wfIsolation(t T, s store.Workflows) {
	t.Helper()
	w := wfAt("ci", "v1", "a", 0)
	_, _ = s.PutWorkflow(ctx, w)
	w.Source[0] = 'x'
	got, _ := s.GetWorkflow(ctx, "ci", "v1")
	got.Source[0] = 'y'
	if again, _ := s.GetWorkflow(ctx, "ci", "v1"); string(again.Source) != "a" {
		t.Fatal("aliased:", string(again.Source))
	}
}
