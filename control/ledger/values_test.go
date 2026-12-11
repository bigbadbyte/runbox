package ledger

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

const declared = `on: push
jobs:
  build: {runs-on: x, secrets: [A, B], steps: [{run: "true"}]}
  test: {runs-on: x, secrets: [B], steps: [{run: "true"}]}
  docs: {runs-on: x, secrets: [], steps: [{run: "true"}]}
`

// valuesSetup is setup with a workflow and stored vars and secrets.
func valuesSetup(t *testing.T, src string) (Local, sched.Lease) {
	t.Helper()
	l, lease := setup(t)
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.Workflow, r.Source = "ci", []byte(src); return nil })
	vars, secrets := &kv.Memory{}, &kv.Memory{}
	_ = vars.Set(bg, "REGION", "eu")
	for _, n := range []string{"A", "B", "C"} {
		_ = secrets.Set(bg, n, "s-"+n)
	}
	l.Vars, l.Secrets = vars, secrets
	return l, lease
}

func TestValuesDeclared(t *testing.T) {
	l, lease := valuesSetup(t, declared)
	v, err := l.Values(bg, lease)
	if err != nil || !reflect.DeepEqual(v.Vars, map[string]string{"REGION": "eu"}) ||
		!reflect.DeepEqual(v.Secrets, map[string]string{"A": "s-A", "B": "s-B"}) {
		t.Fatalf("%+v %v", v, err)
	}
}

// A job that declares no secrets: may see all of them (GitHub's rule).
func TestValuesUndeclared(t *testing.T) {
	l, lease := valuesSetup(t, "on: push\njobs:\n  build: {runs-on: x, steps: [{run: \"true\"}]}\n")
	if v, err := l.Values(bg, lease); err != nil || len(v.Secrets) != 3 {
		t.Fatalf("%+v %v", v, err)
	}
}

// Jobs that all declare secrets: [] get none, and no store is read.
func TestValuesNone(t *testing.T) {
	l, lease := valuesSetup(t, "on: push\njobs:\n  build: {runs-on: x, secrets: [], steps: [{run: \"true\"}]}\n")
	l.Secrets = broken{}
	if v, err := l.Values(bg, lease); err != nil || len(v.Secrets) != 0 || v.Secrets == nil {
		t.Fatalf("%+v %v", v, err)
	}
	l.Vars, l.Secrets = nil, nil
	if v, err := l.Values(bg, lease); err != nil || v.Vars == nil || len(v.Vars) != 0 {
		t.Fatalf("%+v %v", v, err)
	}
}

// An untrusted run (a fork pull request) gets the variables but no secrets,
// and the secret store isn't read.
func TestValuesUntrusted(t *testing.T) {
	l, lease := valuesSetup(t, declared)
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.Untrusted = true; return nil })
	l.Secrets = broken{}
	if v, err := l.Values(bg, lease); err != nil || len(v.Secrets) != 0 || v.Secrets == nil || v.Vars["REGION"] != "eu" {
		t.Fatalf("%+v %v", v, err)
	}
}

type broken struct{ *kv.Memory }

var errVault = errors.New("vault sealed")

func (broken) Get(context.Context, []string) (map[string]string, error) { return nil, errVault }

func TestValuesRefused(t *testing.T) {
	l, lease := valuesSetup(t, declared)
	stale := lease
	stale.Attempt++
	if _, err := l.Values(bg, stale); !errors.Is(err, sched.ErrStale) {
		t.Fatal("a stale lease got secrets:", err)
	}
	l.Secrets = broken{}
	if _, err := l.Values(bg, lease); !errors.Is(err, errVault) {
		t.Fatal(err)
	}
	l.Vars = broken{}
	if _, err := l.Values(bg, lease); !errors.Is(err, errVault) {
		t.Fatal(err)
	}
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.Source = []byte("jobs: ["); return nil })
	l.Vars = nil
	if _, err := l.Values(bg, lease); err == nil {
		t.Fatal("a broken workflow")
	}
	l.Store = failingGet{l.Store}
	if _, err := l.Values(bg, lease); !errors.Is(err, errDisk) {
		t.Fatal(err)
	}
}

type failingGet struct{ store.Store }

func (failingGet) GetRun(context.Context, string) (store.Run, error) { return store.Run{}, errDisk }

// A run reads its workflow's scope over the global values; a workflow
// named by a file path has no scope.
func TestValuesScoped(t *testing.T) {
	l, lease := valuesSetup(t, declared)
	vars, secrets := &kv.Layered{Store: l.Vars}, &kv.Layered{Store: l.Secrets}
	ci, _ := secrets.In(kv.Scope{Kind: kv.KindWorkflow, Name: "ci"})
	_ = ci.Set(bg, "A", "ci-A")
	_ = ci.Set(bg, "C", "ci-C")
	civ, _ := vars.In(kv.Scope{Kind: kv.KindWorkflow, Name: "ci"})
	_ = civ.Set(bg, "REGION", "us")
	l.Vars, l.Secrets = vars, secrets
	v, err := l.Values(bg, lease)
	if err != nil || v.Vars["REGION"] != "us" || !reflect.DeepEqual(v.Secrets, map[string]string{"A": "ci-A", "B": "s-B"}) {
		t.Fatalf("%+v %v", v, err)
	}
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error { r.Workflow = ".github/workflows/ci.yml"; return nil })
	if v, err := l.Values(bg, lease); err != nil || v.Vars["REGION"] != "eu" || v.Secrets["A"] != "s-A" {
		t.Fatalf("%+v %v", v, err)
	}
}
