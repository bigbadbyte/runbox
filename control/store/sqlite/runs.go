package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/bigbadbyte/runbox/control/store"
)

const runCols = "id, workflow, version, source, inputs, state, created, finished, jobs, priority, grp, cancel_in_progress, labels, rerun_of, " +
	"event, untrusted, payload, needs"

type scanner interface{ Scan(dest ...any) error }

func scanRun(sc scanner) (store.Run, error) {
	var (
		r                        store.Run
		inputs, jobs, lbl, needs []byte
		created, finished        int64
	)
	if err := sc.Scan(&r.ID, &r.Workflow, &r.Version, &r.Source, &inputs, &r.State, &created, &finished, &jobs, &r.Priority, &r.Group,
		&r.CancelInProgress, &lbl, &r.RerunOf, &r.Event, &r.Untrusted, &r.Payload, &needs); err != nil {
		return store.Run{}, err
	}
	r.Created, r.Finished = fromNanos(created), fromNanos(finished)
	if err := json.Unmarshal(inputs, &r.Inputs); err != nil {
		return store.Run{}, err
	}
	if err := json.Unmarshal(lbl, &r.Labels); err != nil {
		return store.Run{}, err
	}
	if len(r.Labels) == 0 {
		r.Labels = nil
	}
	if err := json.Unmarshal(needs, &r.Needs); err != nil {
		return store.Run{}, err
	}
	return r, json.Unmarshal(jobs, &r.Jobs)
}

func (s *Store) CreateRun(ctx context.Context, r store.Run) error {
	e, err := encode(r)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, "INSERT INTO runs ("+runCols+") VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) ON CONFLICT (id) DO NOTHING",
		r.ID, r.Workflow, r.Version, r.Source, e.inputs, r.State, nanos(r.Created), nanos(r.Finished), e.jobs, r.Priority, r.Group,
		r.CancelInProgress, e.labels, r.RerunOf, r.Event, r.Untrusted, r.Payload, e.needs)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		return firstErr(err, store.ErrExists)
	}
	return nil
}

func firstErr(errs ...error) error {
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetRun(ctx context.Context, id string) (store.Run, error) {
	r, err := scanRun(s.db.QueryRowContext(ctx, "SELECT "+runCols+" FROM runs WHERE id = ?", id))
	return r, errNoRun(err)
}

func (s *Store) ListRuns(ctx context.Context, f store.Filter) ([]store.Run, error) {
	var where []string
	var args []any
	if f.Workflow != "" {
		where, args = append(where, "workflow = ?"), append(args, f.Workflow)
	}
	if f.State != "" {
		where, args = append(where, "state = ?"), append(args, f.State)
	}
	q := "SELECT " + runCols + " FROM runs"
	if where != nil {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	limit := -1 // SQLite: no limit
	if f.Limit > 0 {
		limit = f.Limit
	}
	rows, err := s.db.QueryContext(ctx, q+" ORDER BY created DESC, id DESC LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) UpdateRun(ctx context.Context, id string, fn func(*store.Run) error) (store.Run, error) {
	var out store.Run
	err := s.tx(ctx, func(tx *sql.Tx) error {
		r, err := scanRun(tx.QueryRowContext(ctx, "SELECT "+runCols+" FROM runs WHERE id = ?", id))
		if err != nil {
			return errNoRun(err)
		}
		if err := fn(&r); err != nil {
			return err
		}
		r.ID = id // the key can't change
		e, err := encode(r)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE runs SET workflow = ?, version = ?, source = ?, inputs = ?, state = ?,
			created = ?, finished = ?, jobs = ?, priority = ?, grp = ?, cancel_in_progress = ?, labels = ?,
			rerun_of = ?, event = ?, untrusted = ?, payload = ?, needs = ? WHERE id = ?`,
			r.Workflow, r.Version, r.Source, e.inputs, r.State, nanos(r.Created), nanos(r.Finished), e.jobs, r.Priority, r.Group,
			r.CancelInProgress, e.labels, r.RerunOf, r.Event, r.Untrusted, r.Payload, e.needs, id)
		out = r
		return err
	})
	if err != nil {
		return store.Run{}, err
	}
	return out, nil
}
