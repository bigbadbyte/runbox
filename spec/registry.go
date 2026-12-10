package spec

import (
	"sort"
	"sync"

	"gopkg.in/yaml.v3"
)

// StepKind is a kind of step (run, docker://, a local workflow, an
// action...). Adding a kind is a new type plus RegisterStepKind.
type StepKind interface {
	// Name is the kind's name (Step.Kind).
	Name() string
	// Claims reports whether this kind handles the step. At most one
	// registered kind may claim a step.
	Claims(s *Step) bool
	// Validate checks the kind's own rules.
	Validate(r Reporter, s *Step)
}

// TriggerKind is an event in `on:`. Adding one is a new type plus
// RegisterTrigger.
type TriggerKind interface {
	// Event is the event name (`push`, `schedule`, ...).
	Event() string
	// Decode reads the event's configuration (n may be nil: no config).
	Decode(d *Decoder, n *yaml.Node) any
}

// Trigger is one event of `on:`. Known is false for events runbox accepts
// but never fires; Config is what the TriggerKind decoded.
type Trigger struct {
	Event  string
	At     Pos
	Known  bool
	Config any
}

type registry[T any] struct {
	mu    sync.RWMutex
	items map[string]T
	order []string
}

func (r *registry[T]) add(name string, v T, what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.items == nil {
		r.items = map[string]T{}
	}
	if _, dup := r.items[name]; dup {
		panic("spec: duplicate " + what + " " + name)
	}
	r.items[name] = v
	r.order = append(r.order, name)
}

// remove drops an item (tests restore the registries with it).
func (r *registry[T]) remove(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.items, name)
	for i, n := range r.order {
		if n == name {
			r.order = append(r.order[:i], r.order[i+1:]...)
			return
		}
	}
}

func (r *registry[T]) get(name string) (T, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	v, ok := r.items[name]
	return v, ok
}

// all returns the items in registration order.
func (r *registry[T]) all() []T {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]T, len(r.order))
	for i, n := range r.order {
		out[i] = r.items[n]
	}
	return out
}

func (r *registry[T]) names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := append([]string(nil), r.order...)
	sort.Strings(out)
	return out
}

var (
	stepKinds registry[StepKind]
	triggers  registry[TriggerKind]
)

// RegisterStepKind adds a step kind. Duplicate names panic.
func RegisterStepKind(k StepKind) { stepKinds.add(k.Name(), k, "step kind") }

// StepKinds returns the registered step kind names, sorted.
func StepKinds() []string { return stepKinds.names() }

// RegisterTrigger adds a trigger. Duplicate events panic.
func RegisterTrigger(t TriggerKind) { triggers.add(t.Event(), t, "trigger") }

// Triggers returns the registered events, sorted.
func Triggers() []string { return triggers.names() }
