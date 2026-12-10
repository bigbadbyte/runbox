// Package plan turns a workflow into a graph of jobs to run (RFC 004
// design 1). It is pure: no I/O, no sandboxes. Matrices are expanded per
// job when the job is about to start (Expand), because a matrix may use the
// outputs of the jobs it needs.
package plan

import (
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
)

// Node is one job of the plan with its resolved dependencies.
type Node struct {
	Job   *spec.Job
	Needs []*Node
	index int // document order
}

// ID is the job id.
func (n *Node) ID() string { return n.Job.ID }

// Plan is the jobs to run in a dependency order (a job after all it needs;
// ties in document order).
type Plan struct {
	Workflow *spec.Workflow
	Nodes    []*Node
}

// Node returns the node of a job id, or nil.
func (p *Plan) Node(id string) *Node {
	for _, n := range p.Nodes {
		if n.ID() == id {
			return n
		}
	}
	return nil
}

// Dependents returns the nodes that need n directly.
func (p *Plan) Dependents(n *Node) []*Node {
	var out []*Node
	for _, m := range p.Nodes {
		for _, d := range m.Needs {
			if d == n {
				out = append(out, m)
			}
		}
	}
	return out
}

// ErrUnknownJob: a selected job is not in the workflow.
var ErrUnknownJob = errors.New("plan: unknown job")

// New plans w. With jobs given, only those and everything they need
// (transitively) are planned. w must be valid (spec.Parse without errors):
// unknown needs and cycles are reported here too, as a safety net.
func New(w *spec.Workflow, jobs ...string) (*Plan, error) {
	nodes := map[string]*Node{}
	for i, j := range w.Jobs {
		nodes[j.ID] = &Node{Job: j, index: i}
	}
	for _, n := range nodes {
		for _, need := range n.Job.Needs {
			dep, ok := nodes[need.Value]
			if !ok {
				return nil, fmt.Errorf("%w %q (needed by %q)", ErrUnknownJob, need.Value, n.ID())
			}
			n.Needs = append(n.Needs, dep)
		}
	}
	roots, err := selected(nodes, w, jobs)
	if err != nil {
		return nil, err
	}
	order, err := topo(roots)
	if err != nil {
		return nil, err
	}
	return &Plan{Workflow: w, Nodes: order}, nil
}

func selected(nodes map[string]*Node, w *spec.Workflow, jobs []string) ([]*Node, error) {
	if len(jobs) == 0 {
		jobs = make([]string, len(w.Jobs))
		for i, j := range w.Jobs {
			jobs[i] = j.ID
		}
	}
	out := make([]*Node, 0, len(jobs))
	for _, id := range jobs {
		n, ok := nodes[id]
		if !ok {
			return nil, fmt.Errorf("%w %q", ErrUnknownJob, id)
		}
		out = append(out, n)
	}
	return out, nil
}

// topo orders the roots and everything they need: Kahn's algorithm, ready
// jobs taken in document order.
func topo(roots []*Node) ([]*Node, error) {
	all := closure(roots)
	waiting := map[*Node]int{}
	for _, n := range all {
		waiting[n] = len(n.Needs)
	}
	var order []*Node
	for len(order) < len(all) {
		ready := readyNodes(all, waiting)
		if len(ready) == 0 {
			return nil, fmt.Errorf("plan: needs cycle among %s", strings.Join(ids(pending(all, waiting)), ", "))
		}
		for _, n := range ready {
			waiting[n] = -1
			order = append(order, n)
			for _, m := range all {
				for _, d := range m.Needs {
					if d == n {
						waiting[m]--
					}
				}
			}
		}
	}
	return order, nil
}

func readyNodes(all []*Node, waiting map[*Node]int) []*Node {
	var out []*Node
	for _, n := range all {
		if waiting[n] == 0 {
			out = append(out, n)
		}
	}
	return out
}

func pending(all []*Node, waiting map[*Node]int) []*Node {
	var out []*Node
	for _, n := range all {
		if waiting[n] > 0 {
			out = append(out, n)
		}
	}
	return out
}

// closure is roots plus everything they need, in document order.
func closure(roots []*Node) []*Node {
	seen := map[*Node]bool{}
	var walk func(n *Node)
	walk = func(n *Node) {
		if seen[n] {
			return
		}
		seen[n] = true
		for _, d := range n.Needs {
			walk(d)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	out := make([]*Node, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].index < out[j].index })
	return out
}

func ids(ns []*Node) []string {
	out := make([]string, len(ns))
	for i, n := range ns {
		out[i] = n.ID()
	}
	return out
}
