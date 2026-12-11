// Package sqlite is the SQLite store.Store (RFC 005 design 6), the server's
// default: one file, pure Go (modernc.org/sqlite, no cgo). It passes
// storetest.Contract like store.Memory.
package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// migrations bring the schema up to date in order (PRAGMA user_version
// counts the applied ones); add a change: append an entry, never edit one.
var migrations = []string{
	`CREATE TABLE runs (
		id TEXT PRIMARY KEY, workflow TEXT NOT NULL, version TEXT NOT NULL, source BLOB,
		inputs TEXT NOT NULL, state TEXT NOT NULL, created INTEGER NOT NULL, finished INTEGER NOT NULL,
		jobs TEXT NOT NULL);
	CREATE INDEX runs_created ON runs (created DESC, id DESC);
	CREATE TABLE events (
		run TEXT NOT NULL REFERENCES runs (id), seq INTEGER NOT NULL, at INTEGER NOT NULL,
		job TEXT NOT NULL, type TEXT NOT NULL, data BLOB, PRIMARY KEY (run, seq));`,
	`ALTER TABLE runs ADD COLUMN priority INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE runs ADD COLUMN grp TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN cancel_in_progress INTEGER NOT NULL DEFAULT 0;`,
	`ALTER TABLE runs ADD COLUMN labels TEXT NOT NULL DEFAULT '[]';`,
	`ALTER TABLE runs ADD COLUMN rerun_of TEXT NOT NULL DEFAULT '';`,
	`CREATE TABLE workflows (
		name TEXT NOT NULL, version TEXT NOT NULL, source BLOB, created INTEGER NOT NULL,
		PRIMARY KEY (name, version));
	CREATE INDEX workflows_created ON workflows (created DESC);`,
	`ALTER TABLE runs ADD COLUMN event TEXT NOT NULL DEFAULT '';
	ALTER TABLE runs ADD COLUMN untrusted INTEGER NOT NULL DEFAULT 0;
	ALTER TABLE runs ADD COLUMN payload BLOB;`,
	`ALTER TABLE runs ADD COLUMN needs TEXT NOT NULL DEFAULT '{}';`,
}

// Store is a store.Store in a SQLite database. One connection serialises
// all access, which makes UpdateRun's read-modify-write atomic.
type Store struct{ db *sql.DB }

// Open opens (creating if needed) the database at path (":memory:" for a
// throwaway one) and migrates it.
func Open(ctx context.Context, path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func (s *Store) migrate(ctx context.Context) error {
	for _, p := range []string{"PRAGMA journal_mode = WAL", "PRAGMA busy_timeout = 5000", "PRAGMA foreign_keys = ON"} {
		if _, err := s.db.ExecContext(ctx, p); err != nil {
			return fmt.Errorf("sqlite: %s: %w", p, err)
		}
	}
	var have int
	if err := s.db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&have); err != nil {
		return err
	}
	if have > len(migrations) {
		return fmt.Errorf("sqlite: schema version %d is newer than this runbox (%d)", have, len(migrations))
	}
	for i := have; i < len(migrations); i++ {
		err := s.tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, migrations[i]); err != nil {
				return err
			}
			_, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", i+1))
			return err
		})
		if err != nil {
			return fmt.Errorf("sqlite: migration %d: %w", i+1, err)
		}
	}
	return nil
}

// tx runs fn in a transaction, committing when it returns nil.
func (s *Store) tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// nanos stores a time; the zero time is 0.
func nanos(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func fromNanos(n int64) time.Time {
	if n == 0 {
		return time.Time{}
	}
	return time.Unix(0, n).UTC()
}

// errNoRun maps a missing row to store.ErrNotFound.
func errNoRun(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	return err
}

// encoded are a run's JSON columns.
type encoded struct{ inputs, jobs, labels, needs []byte }

func encode(r store.Run) (encoded, error) {
	var e encoded
	var err error
	if e.inputs, err = json.Marshal(r.Inputs); err != nil {
		return e, fmt.Errorf("sqlite: inputs: %w", err)
	}
	if r.Labels == nil {
		r.Labels = []string{}
	}
	e.labels, _ = json.Marshal(r.Labels) // strings always marshal
	e.needs, _ = json.Marshal(r.Needs)   // numbers always marshal
	e.jobs, err = json.Marshal(r.Jobs)
	return e, err
}
