package store

import (
	"context"
	"sort"
)

func (m *Memory) PutWorkflow(_ context.Context, w Workflow) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, have := range m.wfs {
		if have.Name == w.Name && have.Version == w.Version {
			return false, nil
		}
	}
	w.Source = append([]byte(nil), w.Source...)
	m.wfs = append(m.wfs, w)
	return true, nil
}

func (m *Memory) GetWorkflow(_ context.Context, name, version string) (Workflow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out *Workflow
	for i, w := range m.wfs {
		if w.Name == name && (w.Version == version || version == "" && (out == nil || newer(w, *out))) {
			out = &m.wfs[i]
		}
	}
	if out == nil {
		return Workflow{}, ErrNotFound
	}
	w := *out
	w.Source = append([]byte(nil), w.Source...)
	return w, nil
}

func (m *Memory) ListWorkflows(_ context.Context, name string) ([]Workflow, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var out []Workflow
	for _, w := range m.wfs {
		if name == "" || w.Name == name {
			w.Source = nil
			out = append(out, w)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return newer(out[i], out[j]) })
	return out, nil
}

// newer orders versions newest first (then by name and version, for a
// stable list).
func newer(a, b Workflow) bool {
	if !a.Created.Equal(b.Created) {
		return a.Created.After(b.Created)
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	return a.Version > b.Version
}
