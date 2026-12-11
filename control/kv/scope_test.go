package kv

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestLayeredContract(t *testing.T) {
	l := &Layered{Store: &Memory{}}
	contract(t, l)
	in, err := l.In(Scope{KindWorkflow, "ci"})
	if err != nil {
		t.Fatal(err)
	}
	contract(t, in)
}

func TestCheckScope(t *testing.T) {
	for _, good := range []string{"workflow:ci", "workflow:a.b-c_1", "environment:prod"} {
		if _, err := ParseScope(good); err != nil {
			t.Error(good, err)
		}
	}
	for _, bad := range []string{"", "workflow", "workflow:", "team:ci", "workflow:../x", "workflow:a/b", "workflow:.x"} {
		if _, err := ParseScope(bad); !errors.Is(err, ErrScope) {
			t.Error(bad, err)
		}
	}
	if s := (Scope{KindWorkflow, "ci"}).String(); s != "workflow.ci" {
		t.Fatal(s)
	}
}

// A scope's values override the global ones; other scopes don't leak in.
func TestMerged(t *testing.T) {
	l := &Layered{Store: &Memory{}}
	_ = l.Set(bg, "A", "global")
	_ = l.Set(bg, "B", "global")
	ci, _ := l.In(Scope{KindWorkflow, "ci"})
	_ = ci.Set(bg, "A", "ci")
	_ = ci.Set(bg, "C", "ci")
	other, _ := l.In(Scope{KindWorkflow, "other"})
	_ = other.Set(bg, "D", "other")
	got, err := Merged(bg, l, nil, Scope{KindWorkflow, "ci"})
	if want := map[string]string{"A": "ci", "B": "global", "C": "ci"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	if got, _ := Merged(bg, l, []string{"B", "C"}, Scope{KindWorkflow, "ci"}); len(got) != 2 {
		t.Fatal(got)
	}
	if again, _ := l.In(Scope{KindWorkflow, "ci"}); again != ci {
		t.Fatal("a scope's store is kept")
	}
	plain := &Memory{}
	_ = plain.Set(bg, "A", "x")
	if got, err := Merged(bg, plain, nil, Scope{KindWorkflow, "ci"}); err != nil || got["A"] != "x" {
		t.Fatal(got, err)
	}
}

// brokenStore fails every read.
type brokenStore struct{ Memory }

var errBroken = errors.New("broken")

func (*brokenStore) Get(context.Context, []string) (map[string]string, error) { return nil, errBroken }

func TestMergedErrors(t *testing.T) {
	bad := &Layered{Store: &Memory{}, Open: func(Scope) Store { return &brokenStore{} }}
	if _, err := Merged(bg, bad, nil, Scope{KindWorkflow, "ci"}); !errors.Is(err, errBroken) {
		t.Fatal(err)
	}
	if _, err := Merged(bg, bad, nil, Scope{"team", "x"}); !errors.Is(err, ErrScope) {
		t.Fatal(err)
	}
	if _, err := Merged(bg, &Layered{Store: &brokenStore{}}, nil); !errors.Is(err, errBroken) {
		t.Fatal(err)
	}
}

func TestIn(t *testing.T) {
	m := &Memory{}
	if st, err := In(m, Scope{}); err != nil || st != m {
		t.Fatal(st, err)
	}
	if _, err := In(m, Scope{KindWorkflow, "ci"}); !errors.Is(err, ErrNoScopes) {
		t.Fatal(err)
	}
	l := &Layered{Store: m}
	if st, err := In(l, Scope{KindWorkflow, "ci"}); err != nil || st == nil {
		t.Fatal(st, err)
	}
}

// FileScopes keeps each scope in a sealed file beside the global one.
func TestFileScopes(t *testing.T) {
	dir := t.TempDir()
	key, _ := ParseKey(NewKey())
	l := FileScopes(filepath.Join(dir, "secrets.db"), key)
	in, _ := l.In(Scope{KindWorkflow, "ci"})
	if err := in.Set(bg, "TOKEN", "plain-text-value"); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "secrets.db.workflow.ci"))
	if err != nil || len(b) == 0 || reflect.DeepEqual(b, []byte("plain-text-value")) {
		t.Fatal(err)
	}
	reopened, _ := FileScopes(filepath.Join(dir, "secrets.db"), key).In(Scope{KindWorkflow, "ci"})
	if got, _ := reopened.Get(bg, nil); got["TOKEN"] != "plain-text-value" {
		t.Fatal(got)
	}
}
