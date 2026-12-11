package store

import (
	"context"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var ctx = context.Background()

func read(t *testing.T, rc io.ReadCloser, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func TestCacheDir(t *testing.T) {
	c := CacheDir{Dir: filepath.Join(t.TempDir(), "c")}
	if _, _, err := c.Restore(ctx, "k", []string{"k"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for i, k := range []string{"go-linux-1", "go-linux-2/with slash", "go-mac-1"} {
		if err := c.Save(ctx, k, strings.NewReader("v:"+k)); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(time.Duration(i-10) * time.Minute) // saved in this order
		_ = os.Chtimes(filepath.Join(c.Dir, hex.EncodeToString([]byte(k))), at, at)
	}
	if err := c.Save(ctx, "go-mac-1", strings.NewReader("x")); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	if err := c.Save(ctx, "", strings.NewReader("x")); err == nil {
		t.Fatal("want empty key error")
	}
	rc, k, err := c.Restore(ctx, "go-mac-1", nil)
	if read(t, rc, err) != "v:go-mac-1" || k != "go-mac-1" {
		t.Fatal(k)
	}
	rc, k, err = c.Restore(ctx, "go-linux-3", []string{"nope-", "go-linux-"})
	if read(t, rc, err) != "v:go-linux-2/with slash" || k != "go-linux-2/with slash" {
		t.Fatal(k)
	}
	_ = os.WriteFile(filepath.Join(c.Dir, "not-hex"), nil, 0o600)
	_ = os.Mkdir(filepath.Join(c.Dir, "abcd"), 0o700)
	if _, _, err := c.Restore(ctx, "zz", []string{"zz"}); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
}

func TestCacheDirErrors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, nil, 0o600)
	c := CacheDir{Dir: file}
	if err := c.Save(ctx, "k", strings.NewReader("")); err == nil {
		t.Fatal("want mkdir error")
	}
	if _, _, err := c.Restore(ctx, "k", []string{"k"}); err == nil || errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err := (CacheDir{Dir: t.TempDir()}).Save(ctx, "k", errReader{}); err == nil {
		t.Fatal("want read error")
	}
	ro := t.TempDir()
	_ = os.Chmod(ro, 0o500)
	defer os.Chmod(ro, 0o700)
	if os.Geteuid() != 0 {
		if err := (CacheDir{Dir: ro}).Save(ctx, "k", strings.NewReader("")); err == nil {
			t.Fatal("want create error")
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

func TestArtifactDir(t *testing.T) {
	a := ArtifactDir{Dir: t.TempDir()}
	if l, err := a.List(ctx, "r1"); err != nil || l != nil {
		t.Fatal(l, err)
	}
	if err := a.Put(ctx, "r1", "dist.tar", strings.NewReader("d")); err != nil {
		t.Fatal(err)
	}
	if err := a.Put(ctx, "r1", "dist.tar", strings.NewReader("d")); !errors.Is(err, ErrExists) {
		t.Fatal(err)
	}
	rc, err := a.Get(ctx, "r1", "dist.tar")
	if got := read(t, rc, err); got != "d" {
		t.Fatal(got)
	}
	if _, err := a.Get(ctx, "r1", "none"); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(a.Dir, "r1", ".tmp-x"), nil, 0o600)
	if l, err := a.List(ctx, "r1"); err != nil || len(l) != 1 || l[0] != "dist.tar" {
		t.Fatal(l, err)
	}
	if fi, _ := os.Stat(filepath.Join(a.Dir, "r1", "dist.tar")); fi.Mode().Perm() != 0o600 {
		t.Fatal(fi.Mode())
	}
}

func TestArtifactNames(t *testing.T) {
	a := ArtifactDir{Dir: t.TempDir()}
	long := strings.Repeat("x", 600)
	for _, c := range [][2]string{{"", "n"}, {"..", "n"}, {"r", "a/b"}, {"r", "."}, {"r", ".tmp-1"}, {"r", long}, {"r/x", "n"}} {
		if err := a.Put(ctx, c[0], c[1], strings.NewReader("")); !errors.Is(err, ErrName) || !strings.Contains(err.Error(), "store: bad") {
			t.Errorf("%q: %v", c, err)
		}
		if _, err := a.Get(ctx, c[0], c[1]); err == nil {
			t.Errorf("get %q", c)
		}
	}
	if _, err := a.List(ctx, "a\\b"); err == nil {
		t.Fatal("list: want bad run")
	}
	file := filepath.Join(a.Dir, "f")
	_ = os.WriteFile(file, nil, 0o600)
	if _, err := (ArtifactDir{Dir: file}).List(ctx, "r"); err == nil {
		t.Fatal("want readdir error")
	}
}
