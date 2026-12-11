package sqlite

import (
	"context"

	"github.com/bigbadbyte/runbox/control/store"
)

// wfOrder lists newest first, as store.Memory does.
const wfOrder = " ORDER BY created DESC, name, version DESC"

func (s *Store) PutWorkflow(ctx context.Context, w store.Workflow) (bool, error) {
	res, err := s.db.ExecContext(ctx, "INSERT INTO workflows (name, version, source, created) VALUES (?, ?, ?, ?) ON CONFLICT DO NOTHING",
		w.Name, w.Version, w.Source, nanos(w.Created))
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

func (s *Store) GetWorkflow(ctx context.Context, name, version string) (store.Workflow, error) {
	q, args := "SELECT name, version, source, created FROM workflows WHERE name = ? AND version = ?", []any{name, version}
	if version == "" {
		q, args = "SELECT name, version, source, created FROM workflows WHERE name = ?"+wfOrder+" LIMIT 1", []any{name}
	}
	var (
		w       store.Workflow
		created int64
	)
	if err := s.db.QueryRowContext(ctx, q, args...).Scan(&w.Name, &w.Version, &w.Source, &created); err != nil {
		return store.Workflow{}, errNoRun(err)
	}
	w.Created = fromNanos(created)
	return w, nil
}

func (s *Store) ListWorkflows(ctx context.Context, name string) ([]store.Workflow, error) {
	q, args := "SELECT name, version, created FROM workflows", []any{}
	if name != "" {
		q, args = q+" WHERE name = ?", append(args, name)
	}
	rows, err := s.db.QueryContext(ctx, q+wfOrder, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Workflow
	for rows.Next() {
		var (
			w       store.Workflow
			created int64
		)
		if err := rows.Scan(&w.Name, &w.Version, &created); err != nil {
			return nil, err
		}
		w.Created = fromNanos(created)
		out = append(out, w)
	}
	return out, rows.Err()
}
