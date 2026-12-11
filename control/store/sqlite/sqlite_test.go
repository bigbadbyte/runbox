package sqlite

import (
	"context"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/cli"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/store/storetest"
)

var ctx = context.Background()

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestContract(t *testing.T) {
	storetest.Contract(t, func(t *testing.T) store.Store { return open(t, ":memory:") })
	storetest.LogsContract(t, func(t *testing.T) store.Logs { return storetest.WithRuns(t, open(t, ":memory:")) })
}

func TestWorkflowsContract(t *testing.T) {
	storetest.WorkflowsContract(t, func(t *testing.T) store.Workflows { return open(t, ":memory:") })
}

func TestContractFile(t *testing.T) {
	storetest.Contract(t, func(t *testing.T) store.Store { return open(t, filepath.Join(t.TempDir(), "state.db")) })
}

// Data survives a reopen; migrations run once.
func TestReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	fin := time.Unix(5, 7).UTC()
	if err := s.CreateRun(ctx, store.Run{ID: "r1", State: store.Succeeded, Finished: fin}); err != nil {
		t.Fatal(err)
	}
	_, _ = s.AppendEvents(ctx, "r1", store.Event{At: fin, Type: "state"})
	_ = s.Close()
	s = open(t, path)
	r, err := s.GetRun(ctx, "r1")
	evs, _ := s.Events(ctx, "r1", 0, 0)
	if err != nil || !r.Finished.Equal(fin) || !r.Created.IsZero() || len(evs) != 1 || !evs[0].At.Equal(fin) {
		t.Fatal(r, evs, err)
	}
}

func TestNewerSchema(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.db")
	s := open(t, path)
	if _, err := s.db.Exec("PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(ctx, path); err == nil || !strings.Contains(err.Error(), "newer") {
		t.Fatal(err)
	}
}

func TestOpenErrors(t *testing.T) {
	if _, err := Open(ctx, filepath.Join(t.TempDir(), "no", "such", "dir", "x.db")); err == nil {
		t.Fatal("opened a file in a missing directory")
	}
	saved := migrations
	defer func() { migrations = saved }()
	migrations = []string{"NOT SQL"}
	if _, err := Open(ctx, ":memory:"); err == nil || !strings.Contains(err.Error(), "migration 1") {
		t.Fatal(err)
	}
}

func TestBadValues(t *testing.T) {
	s := open(t, ":memory:")
	bad := store.Run{ID: "r1", Inputs: map[string]any{"x": math.NaN()}}
	if err := s.CreateRun(ctx, bad); err == nil {
		t.Fatal("NaN input stored")
	}
	_ = s.CreateRun(ctx, store.Run{ID: "r2"})
	if _, err := s.UpdateRun(ctx, "r2", func(r *store.Run) error { r.Inputs = bad.Inputs; return nil }); err == nil {
		t.Fatal("NaN input stored by update")
	}
	if _, err := s.db.Exec("UPDATE runs SET inputs = 'x' WHERE id = 'r2'"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetRun(ctx, "r2"); err == nil {
		t.Fatal("bad inputs read")
	}
	if _, err := s.ListRuns(ctx, store.Filter{}); err == nil {
		t.Fatal("bad inputs listed")
	}
	_, _ = s.db.Exec("UPDATE runs SET inputs = '{}', needs = 'x' WHERE id = 'r2'")
	if _, err := s.GetRun(ctx, "r2"); err == nil {
		t.Fatal("bad needs read")
	}
	_ = s.CreateRun(ctx, store.Run{ID: "r3"})
	_, _ = s.db.Exec("INSERT INTO events (run, seq, at, job, type) VALUES ('r3', 1, 'x', '', '')")
	if _, err := s.Events(ctx, "r3", 0, 0); err == nil {
		t.Fatal("bad event read")
	}
}

// A closed database fails every call with an error (no panic, no
// store.ErrNotFound).
func TestClosed(t *testing.T) {
	s := open(t, ":memory:")
	_ = s.Close()
	errs := []error{s.CreateRun(ctx, store.Run{ID: "r"})}
	_, err := s.GetRun(ctx, "r")
	errs = append(errs, err)
	_, err = s.ListRuns(ctx, store.Filter{Workflow: "w", State: store.Queued})
	errs = append(errs, err)
	_, err = s.UpdateRun(ctx, "r", func(*store.Run) error { return nil })
	errs = append(errs, err)
	_, err = s.AppendEvents(ctx, "r")
	errs = append(errs, err)
	_, err = s.Events(ctx, "r", 0, 0)
	errs = append(errs, err)
	for i, err := range errs {
		if err == nil || errors.Is(err, store.ErrNotFound) {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

func TestRegistered(t *testing.T) {
	tokens := filepath.Join(t.TempDir(), "tokens")
	_ = os.WriteFile(tokens, nil, 0o600)
	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errb := &stopOnServe{cancel: cancel} // stops the server once it serves
	code := cli.Root().Run(sctx, []string{"server", "start", "-listen", "127.0.0.1:0", "-tokens", tokens,
		"-store", "sqlite:" + filepath.Join(t.TempDir(), "s.db")}, cli.IO{Stdout: io.Discard, Stderr: errb})
	if code != 0 || !strings.Contains(errb.String(), "store sqlite:") {
		t.Fatal(code, errb.String())
	}
	code = cli.Root().Run(ctx, []string{"server", "start", "-tokens", tokens, "-store", "sqlite:/nonexistent/x/s.db"},
		cli.IO{Stdout: io.Discard, Stderr: io.Discard})
	if code != 1 {
		t.Fatal(code)
	}
}

type stopOnServe struct {
	strings.Builder
	cancel func()
}

func (w *stopOnServe) Write(p []byte) (int, error) {
	if strings.Contains(string(p), "serving on") {
		w.cancel()
	}
	return w.Builder.Write(p)
}
