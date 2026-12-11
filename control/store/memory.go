package store

import (
	"context"
	"sort"
	"sync"
)

// Memory is the in-memory Store (tests, a single short-lived server). Runs
// are copied in and out, so callers can't change stored state by accident.
type Memory struct {
	mu     sync.RWMutex
	runs   map[string]*Run
	events map[string][]Event
	wfs    []Workflow // registry, in insertion order
}

// NewMemory returns an empty store.
func NewMemory() *Memory {
	return &Memory{runs: map[string]*Run{}, events: map[string][]Event{}}
}

func clone(r Run) Run {
	r.Jobs = append([]Job(nil), r.Jobs...)
	r.Source = append([]byte(nil), r.Source...)
	r.Payload = append([]byte(nil), r.Payload...)
	r.Labels = append([]string(nil), r.Labels...)
	if r.Inputs != nil {
		in := make(map[string]any, len(r.Inputs))
		for k, v := range r.Inputs {
			in[k] = v
		}
		r.Inputs = in
	}
	return r
}

func (m *Memory) CreateRun(_ context.Context, r Run) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, dup := m.runs[r.ID]; dup {
		return ErrExists
	}
	c := clone(r)
	m.runs[r.ID] = &c
	return nil
}

func (m *Memory) GetRun(_ context.Context, id string) (Run, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	r, ok := m.runs[id]
	if !ok {
		return Run{}, ErrNotFound
	}
	return clone(*r), nil
}

func (m *Memory) ListRuns(_ context.Context, f Filter) ([]Run, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Run
	for _, r := range m.runs {
		if (f.Workflow == "" || r.Workflow == f.Workflow) && (f.State == "" || r.State == f.State) {
			out = append(out, clone(*r))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Created.Equal(out[j].Created) {
			return out[i].Created.After(out[j].Created)
		}
		return out[i].ID > out[j].ID
	})
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *Memory) UpdateRun(_ context.Context, id string, fn func(*Run) error) (Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.runs[id]
	if !ok {
		return Run{}, ErrNotFound
	}
	c := clone(*r)
	if err := fn(&c); err != nil {
		return Run{}, err
	}
	c.ID = id // the key can't change
	m.runs[id] = &c
	return clone(c), nil
}

func (m *Memory) AppendEvents(_ context.Context, run string, evs ...Event) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.runs[run]; !ok {
		return 0, ErrNotFound
	}
	log := m.events[run]
	for _, e := range evs {
		e.Seq = int64(len(log)) + 1
		e.Data = append([]byte(nil), e.Data...)
		log = append(log, e)
	}
	m.events[run] = log
	return int64(len(log)), nil
}

func (m *Memory) Events(_ context.Context, run string, after int64, limit int) ([]Event, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if _, ok := m.runs[run]; !ok {
		return nil, ErrNotFound
	}
	log := m.events[run]
	if after < 0 {
		after = 0
	}
	if after >= int64(len(log)) {
		return nil, nil
	}
	out := log[after:]
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	out = append([]Event(nil), out...)
	for i := range out {
		out[i].Data = append([]byte(nil), out[i].Data...)
	}
	return out, nil
}
