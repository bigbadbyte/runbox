package plan

import (
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

func parse(t *testing.T, src string) *spec.Workflow {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	return w
}

const graph = `on: push
jobs:
  lint: {runs-on: x, steps: [{run: a}]}
  test: {runs-on: x, needs: build, steps: [{run: a}]}
  build: {runs-on: x, steps: [{run: a}]}
  deploy: {runs-on: x, needs: [test, lint], steps: [{run: a}]}
  docs: {runs-on: x, steps: [{run: a}]}
`

func order(p *Plan) string { return strings.Join(ids(p.Nodes), ",") }

func TestPlanOrder(t *testing.T) {
	w := parse(t, graph)
	p, err := New(w)
	if err != nil || order(p) != "lint,build,docs,test,deploy" {
		t.Fatalf("%v %v", err, order(p))
	}
	d, deps := p.Node("deploy"), p.Dependents(p.Node("build"))
	if len(d.Needs) != 2 || d.Needs[0].ID() != "test" || p.Node("nope") != nil || len(deps) != 1 || deps[0].ID() != "test" {
		t.Fatal(d.Needs, deps)
	}
}

func TestPlanSelectJobs(t *testing.T) {
	w := parse(t, graph)
	p, err := New(w, "deploy")
	if err != nil || order(p) != "lint,build,test,deploy" {
		t.Fatalf("%v %v", err, order(p))
	}
	p, err = New(w, "docs", "test")
	if err != nil || order(p) != "build,docs,test" {
		t.Fatalf("%v %v", err, order(p))
	}
	if _, err := New(w, "nope"); !errors.Is(err, ErrUnknownJob) {
		t.Fatal(err)
	}
}

// A workflow built by hand (not through Parse) can still be wrong.
func TestPlanSafetyNet(t *testing.T) {
	job := func(id string, needs ...string) *spec.Job {
		j := &spec.Job{ID: id}
		for _, n := range needs {
			j.Needs = append(j.Needs, spec.String{Value: n})
		}
		return j
	}
	if _, err := New(&spec.Workflow{Jobs: []*spec.Job{job("a", "zz")}}); !errors.Is(err, ErrUnknownJob) {
		t.Fatal(err)
	}
	_, err := New(&spec.Workflow{Jobs: []*spec.Job{job("a", "b"), job("b", "a"), job("c")}})
	if err == nil || !strings.Contains(err.Error(), "needs cycle among a, b") {
		t.Fatal(err)
	}
}
