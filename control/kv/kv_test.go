package kv

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
)

var bg = context.Background()

// contract is what every Store does.
func contract(t *testing.T, s Store) {
	t.Helper()
	if names, err := s.Names(bg); err != nil || len(names) != 0 {
		t.Fatal(names, err)
	}
	for _, kv := range [][2]string{{"B", "2"}, {"A_1", "one"}, {"B", "two"}, {"_c", "multi\nline"}} {
		if err := s.Set(bg, kv[0], kv[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{"", "1A", "a-b", "a b", "ä"} {
		if err := s.Set(bg, bad, "x"); !errors.Is(err, ErrName) {
			t.Fatal(bad, err)
		}
	}
	if names, _ := s.Names(bg); !reflect.DeepEqual(names, []string{"A_1", "B", "_c"}) {
		t.Fatal(names)
	}
	if got, _ := s.Get(bg, []string{"B", "nope"}); !reflect.DeepEqual(got, map[string]string{"B": "two"}) {
		t.Fatal(got)
	}
	if err := s.Delete(bg, "A_1"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(bg, "nope"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Get(bg, nil); !reflect.DeepEqual(got, map[string]string{"B": "two", "_c": "multi\nline"}) {
		t.Fatal(got)
	}
}

func TestMemory(t *testing.T) { contract(t, &Memory{}) }

func TestFilePlain(t *testing.T) {
	p := filepath.Join(t.TempDir(), "vars.json")
	contract(t, &File{Path: p})
	b, _ := os.ReadFile(p)
	if !strings.Contains(string(b), `"B":"two"`) {
		t.Fatal(string(b))
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
	if got, _ := (&File{Path: p}).Get(bg, []string{"B"}); got["B"] != "two" {
		t.Fatal("not kept across opens:", got)
	}
}

func TestFileSealed(t *testing.T) {
	p := filepath.Join(t.TempDir(), "secrets")
	key, _ := ParseKey(NewKey())
	contract(t, &File{Path: p, Key: key})
	b, _ := os.ReadFile(p)
	if bytes.Contains(b, []byte("two")) || bytes.Contains(b, []byte(`"B"`)) {
		t.Fatal("plaintext at rest:", string(b))
	}
	if got, _ := (&File{Path: p, Key: key}).Get(bg, nil); got["B"] != "two" {
		t.Fatal(got)
	}
	other, _ := ParseKey(NewKey())
	if _, err := (&File{Path: p, Key: other}).Names(bg); err == nil || !strings.Contains(err.Error(), "wrong key") {
		t.Fatal(err)
	}
	if err := (&File{Path: p, Key: other}).Set(bg, "X", "y"); err == nil {
		t.Fatal("wrote with the wrong key")
	}
	if _, err := (&File{Path: p}).Get(bg, nil); err == nil {
		t.Fatal("read a sealed file as plain")
	}
}

func TestFileErrors(t *testing.T) {
	dir := t.TempDir()
	short := filepath.Join(dir, "short")
	_ = os.WriteFile(short, []byte("abc"), 0o600)
	key, _ := ParseKey(NewKey())
	if _, err := (&File{Path: short, Key: key}).Names(bg); err == nil || !strings.Contains(err.Error(), "not a sealed") {
		t.Fatal(err)
	}
	if err := (&File{Path: filepath.Join(dir, "s"), Key: []byte("short")}).Set(bg, "A", "b"); err == nil {
		t.Fatal("a short key sealed")
	}
	if _, err := (&File{Path: short, Key: []byte("short")}).Names(bg); err == nil {
		t.Fatal("a short key opened")
	}
	if _, err := (&File{Path: dir}).Names(bg); err == nil {
		t.Fatal("read a directory")
	}
	if err := (&File{Path: filepath.Join(dir, "no", "such")}).Set(bg, "A", "b"); err == nil {
		t.Fatal("wrote into a missing directory")
	}
	if err := (&File{Path: dir}).Set(bg, "A", "b"); err == nil {
		t.Fatal("updated a directory")
	}
	if _, err := (&File{Path: dir}).Get(bg, nil); err == nil {
		t.Fatal("read a directory")
	}
}

func TestParseKey(t *testing.T) {
	for _, bad := range []string{"", "zz", strings.Repeat("a", 62)} {
		if _, err := ParseKey(bad); err == nil {
			t.Fatal(bad)
		}
	}
	if k, err := ParseKey(NewKey() + "\n"); err != nil || len(k) != KeySize {
		t.Fatal(k, err)
	}
	if NewKey() == NewKey() {
		t.Fatal("keys repeat")
	}
}

func TestFileConcurrent(t *testing.T) {
	f := &File{Path: filepath.Join(t.TempDir(), "v")}
	var wg sync.WaitGroup
	for _, n := range []string{"A", "B", "C", "D"} {
		wg.Add(1)
		go func() { defer wg.Done(); _ = f.Set(bg, n, n) }()
	}
	wg.Wait()
	if names, _ := f.Names(bg); len(names) != 4 {
		t.Fatal("lost writes:", names)
	}
}
