package sqlite

import (
	"context"
	"database/sql"

	"github.com/bigbadbyte/runbox/control/store"
)

// exists reports store.ErrNotFound for an unknown run.
func exists(ctx context.Context, q interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}, run string) error {
	var one int
	return errNoRun(q.QueryRowContext(ctx, "SELECT 1 FROM runs WHERE id = ?", run).Scan(&one))
}

func (s *Store) AppendEvents(ctx context.Context, run string, evs ...store.Event) (int64, error) {
	var last int64
	err := s.tx(ctx, func(tx *sql.Tx) error {
		if err := exists(ctx, tx, run); err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, "SELECT COALESCE(MAX(seq), 0) FROM events WHERE run = ?", run).Scan(&last); err != nil {
			return err
		}
		for _, e := range evs {
			last++
			if _, err := tx.ExecContext(ctx, "INSERT INTO events (run, seq, at, job, type, data) VALUES (?, ?, ?, ?, ?, ?)",
				run, last, nanos(e.At), e.Job, e.Type, e.Data); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return last, nil
}

func (s *Store) Events(ctx context.Context, run string, after int64, limit int) ([]store.Event, error) {
	if err := exists(ctx, s.db, run); err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = -1 // SQLite: no limit
	}
	rows, err := s.db.QueryContext(ctx, "SELECT seq, at, job, type, data FROM events WHERE run = ? AND seq > ? ORDER BY seq LIMIT ?",
		run, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []store.Event
	for rows.Next() {
		var (
			e  store.Event
			at int64
		)
		if err := rows.Scan(&e.Seq, &at, &e.Job, &e.Type, &e.Data); err != nil {
			return nil, err
		}
		e.At = fromNanos(at)
		out = append(out, e)
	}
	return out, rows.Err()
}
