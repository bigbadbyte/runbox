package testutil

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func mkfile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestFakeCloneCheck(t *testing.T) {
	f, dir := NewFakeClone(), t.TempDir()
	if f.Name() != "fake" || f.Check(dir) != nil {
		t.Fatal("dir")
	}
	file := filepath.Join(dir, "f")
	mkfile(t, file, "x")
	if f.Check(file) == nil || f.Check(filepath.Join(dir, "none")) == nil {
		t.Fatal("file or missing accepted")
	}
}

// Snapshot copies the tree; the copy's own bytes are what it wrote after.
func TestFakeCloneSnapshot(t *testing.T) {
	f, dir := NewFakeClone(), t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "dst")
	mkfile(t, filepath.Join(src, "a", "b"), "1234")
	if err := f.Snapshot(src, dst, true); err != nil || !f.ReadOnly[dst] {
		t.Fatalf("snapshot: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "a", "b")); string(b) != "1234" {
		t.Fatalf("copy %q", b)
	}
	if n, err := f.Exclusive(dst); n != 0 || err != nil {
		t.Fatalf("exclusive %d %v", n, err)
	}
	mkfile(t, filepath.Join(dst, "c"), "56")
	if n, _ := f.Total(dst); n != 6 {
		t.Fatalf("total %d", n)
	}
	if n, _ := f.Exclusive(dst); n != 2 {
		t.Fatalf("exclusive %d", n)
	}
	os.Remove(filepath.Join(dst, "a", "b"))
	if n, _ := f.Exclusive(dst); n != 0 {
		t.Fatalf("shrunk below shared: %d", n)
	}
	if f.Snapshot(src, dst, false) == nil {
		t.Fatal("existing dst")
	}
	if f.Snapshot(filepath.Join(dir, "none"), filepath.Join(dir, "d2"), false) == nil {
		t.Fatal("missing src")
	}
	if err := f.Snapshot("", filepath.Join(dir, "empty"), false); err != nil {
		t.Fatalf("empty: %v", err)
	}
	mkfile(t, filepath.Join(dir, "plain"), "x")
	if f.Snapshot("", filepath.Join(dir, "plain", "sub"), false) == nil {
		t.Fatal("dst under a file")
	}
}

func TestFakeCloneUnreadable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads everything")
	}
	f, dir := NewFakeClone(), t.TempDir()
	src := filepath.Join(dir, "src")
	mkfile(t, filepath.Join(src, "x"), "1")
	if err := os.Chmod(filepath.Join(src, "x"), 0); err != nil {
		t.Fatal(err)
	}
	if f.Snapshot(src, filepath.Join(dir, "dst"), false) == nil {
		t.Fatal("unreadable file copied")
	}
}

func TestFakeCloneDeleteLimitFree(t *testing.T) {
	f, dir := NewFakeClone(), t.TempDir()
	p := filepath.Join(dir, "v")
	if err := f.Snapshot("", p, true); err != nil {
		t.Fatal(err)
	}
	if err := f.Limit(p, 10); err != nil || f.Limits[p] != 10 {
		t.Fatalf("limit %v", err)
	}
	if err := f.Delete(p); err != nil || f.ReadOnly[p] || f.Limits[p] != 0 {
		t.Fatalf("delete %v", err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("still there")
	}
	if b, _ := f.Free(""); b != 1<<40 {
		t.Fatalf("free %d", b)
	}
	if s, _ := f.Size(""); s != 2<<40 {
		t.Fatalf("size %d", s)
	}
	f.SetFree(3 << 40)
	if s, _ := f.Size(""); s != 3<<40 {
		t.Fatalf("size never below free: %d", s)
	}
	if _, err := f.Total(filepath.Join(dir, "none")); err == nil {
		t.Fatal("total of missing path")
	}
	if _, err := f.Exclusive(filepath.Join(dir, "none")); err == nil {
		t.Fatal("exclusive of missing path")
	}
}

// Fail makes the named operation return the error.
func TestFakeCloneFail(t *testing.T) {
	f, dir := NewFakeClone(), t.TempDir()
	boom := errors.New("boom")
	for _, op := range []string{"Snapshot", "Delete", "Total", "Limit"} {
		f.Fail[op] = boom
	}
	if !errors.Is(f.Snapshot("", filepath.Join(dir, "v"), false), boom) || !errors.Is(f.Delete(dir), boom) ||
		!errors.Is(f.Limit(dir, 1), boom) {
		t.Fatal("snapshot/delete/limit")
	}
	if _, err := f.Total(dir); !errors.Is(err, boom) {
		t.Fatal("total")
	}
}
