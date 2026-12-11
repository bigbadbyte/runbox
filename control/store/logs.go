package store

import "context"

// WithLogs is s with its run logs kept in logs instead (s keeps only
// state): events of a run s doesn't have are refused with ErrNotFound, as
// any Store does. If s keeps workflows (Workflows), so does the result.
func WithLogs(s Store, logs Logs) Store { return keepRegistry(s, split{Store: s, logs: logs}) }

// OnEnd is s calling ended with each run an UpdateRun moved into a final
// state (succeeded, failed, cancelled, timed-out), after it is stored.
func OnEnd(s Store, ended func(Run)) Store { return keepRegistry(s, endHook{Store: s, ended: ended}) }

// keepRegistry is wrapped, still keeping orig's workflows if it does.
func keepRegistry(orig, wrapped Store) Store {
	if w, ok := orig.(Workflows); ok {
		return withRegistry{Store: wrapped, Workflows: w}
	}
	return wrapped
}

type withRegistry struct {
	Store
	Workflows
}

type split struct {
	Store
	logs Logs
}

func (s split) AppendEvents(ctx context.Context, run string, evs ...Event) (int64, error) {
	if _, err := s.GetRun(ctx, run); err != nil {
		return 0, err
	}
	return s.logs.AppendEvents(ctx, run, evs...)
}

func (s split) Events(ctx context.Context, run string, after int64, limit int) ([]Event, error) {
	if _, err := s.GetRun(ctx, run); err != nil {
		return nil, err
	}
	return s.logs.Events(ctx, run, after, limit)
}

type endHook struct {
	Store
	ended func(Run)
}

func (h endHook) UpdateRun(ctx context.Context, id string, fn func(*Run) error) (Run, error) {
	var was State
	r, err := h.Store.UpdateRun(ctx, id, func(r *Run) error {
		was = r.State
		return fn(r)
	})
	if err == nil && !was.Final() && r.State.Final() {
		h.ended(r)
	}
	return r, err
}
