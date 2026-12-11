package logfile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/store/storetest"
)

var bg = context.Background()

func TestContract(t *testing.T) {
	storetest.LogsContract(t, func(t *testing.T) store.Logs { return &Files{Dir: t.TempDir(), Chunk: 7} })
	storetest.LogsContract(t, func(t *testing.T) store.Logs { return &Files{Dir: t.TempDir()} })
}

// A store with file logs passes the whole store contract, and its
// registry stays.
func TestWithLogs(t *testing.T) {
	storetest.Contract(t, func(t *testing.T) store.Store {
		return store.WithLogs(store.NewMemory(), &Files{Dir: t.TempDir(), Chunk: 2})
	})
	storetest.WorkflowsContract(t, func(t *testing.T) store.Workflows {
		return store.WithLogs(store.NewMemory(), &Files{Dir: t.TempDir()}).(store.Workflows)
	})
	var noReg struct{ store.Store }
	noReg.Store = store.NewMemory()
	if _, ok := store.WithLogs(noReg, &Files{}).(store.Workflows); ok {
		t.Fatal("registry made up")
	}
}

// A new Files reads what an old one wrote, chunk by chunk, and drops a
// line cut short by a crash.
func TestReopen(t *testing.T) {
	dir := t.TempDir()
	a := &Files{Dir: dir, Chunk: 3}
	if _, err := a.AppendEvents(bg, "r1", make([]store.Event, 5)...); err != nil {
		t.Fatal(err)
	}
	if names := ls(t, filepath.Join(dir, "r1")); names != "000000000001.jsonl 000000000004.jsonl" {
		t.Fatal(names)
	}
	fh, _ := os.OpenFile(filepath.Join(dir, "r1", "000000000004.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
	_, _ = fh.WriteString(`{"seq":6,"ty`)
	_ = fh.Close()
	b := &Files{Dir: dir, Chunk: 3}
	if last, err := b.AppendEvents(bg, "r1", store.Event{Type: "x"}); err != nil || last != 6 {
		t.Fatal(last, err)
	}
	evs, err := b.Events(bg, "r1", 4, 0)
	if err != nil || len(evs) != 2 || evs[1].Type != "x" {
		t.Fatal(evs, err)
	}
}

func ls(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return strings.Join(out, " ")
}

func TestErrors(t *testing.T) {
	f := &Files{Dir: t.TempDir()}
	for _, id := range []string{"", "../x", "a/b", ".."} {
		if _, err := f.AppendEvents(bg, id); !errors.Is(err, ErrRunName) {
			t.Fatal(id, err)
		}
		if _, err := f.Events(bg, id, 0, 0); !errors.Is(err, ErrRunName) {
			t.Fatal(id, err)
		}
	}
	file := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(file, nil, 0o600)
	notDir := &Files{Dir: file}
	if _, err := notDir.AppendEvents(bg, "r1", store.Event{}); err == nil {
		t.Fatal("wrote under a file")
	}
	if _, err := notDir.Events(bg, "r1", 0, 0); err == nil {
		t.Fatal("read under a file")
	}
}

func TestCorrupt(t *testing.T) {
	dir := t.TempDir()
	f := &Files{Dir: dir}
	_ = os.MkdirAll(filepath.Join(dir, "r1"), 0o700)
	_ = os.WriteFile(filepath.Join(dir, "r1", "000000000001.jsonl"), []byte("nope\n"), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "r1", "stray.txt"), nil, 0o600)
	if _, err := f.Events(bg, "r1", 0, 0); err == nil || !strings.Contains(err.Error(), "000000000001.jsonl") {
		t.Fatal(err)
	}
	_ = os.Chmod(filepath.Join(dir, "r1", "000000000001.jsonl"), 0)
	g := &Files{Dir: dir}
	if _, err := g.Events(bg, "r1", 0, 0); err == nil && os.Geteuid() != 0 {
		t.Fatal("unreadable chunk read")
	}
	f.last["r2"] = 1 // a chunk that went missing
	if _, err := f.Events(bg, "r2", 0, 0); err == nil {
		t.Fatal("missing chunk read")
	}
}
