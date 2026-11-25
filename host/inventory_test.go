package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/internal/inventory"
)

func TestJailInventoryLeftovers(t *testing.T) {
	b := newTestBackend(t, testBinds)
	ctx := context.Background()
	sb, err := b.Create(ctx, sandbox.Spec{Owner: "o", Name: "n"})
	if err != nil {
		t.Fatal(err)
	}
	dir := sb.(*jail).Dir()
	infos, err := b.List(ctx, "o")
	if err != nil || len(infos) != 1 || !infos[0].Running || infos[0].Name != "n" {
		t.Fatalf("live jail: %+v %v", infos, err)
	}
	// The creating process is gone: the jail is a leftover.
	rec, _ := inventory.Read(filepath.Join(dir, ownerFile))
	rec.PID = 1 << 30
	if err := inventory.Write(filepath.Join(dir, ownerFile), rec); err != nil {
		t.Fatal(err)
	}
	if infos, _ := b.List(ctx, "o"); len(infos) != 1 || infos[0].Running {
		t.Fatalf("leftover must not be running: %+v", infos)
	}
	adopted, err := b.Adopt(ctx, filepath.Base(dir), "o")
	if err != nil {
		t.Fatal(err)
	}
	if err := adopted.Remove(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("adopted Remove must tear the jail down: %v", err)
	}
	if infos, _ := b.List(ctx, "o"); len(infos) != 0 {
		t.Fatalf("removed jail still listed: %+v", infos)
	}
}

func TestJailInventorySkipsUnknownDirs(t *testing.T) {
	b := newTestBackend(t, testBinds)
	ctx := context.Background()
	for name, content := range map[string]string{
		"test-jail-norecord": "",
		"test-jail-garbage":  "{",
		"test-jail-renamed":  `{"id":"test-jail-other","owner":"o"}`,
		"other-prefix":       `{"id":"other-prefix","owner":"o"}`,
	} {
		dir := filepath.Join(b.tmp, name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if content != "" {
			if err := os.WriteFile(filepath.Join(dir, ownerFile), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if infos, err := b.List(ctx, "o"); err != nil || len(infos) != 0 {
		t.Fatalf("%+v %v", infos, err)
	}
	for _, id := range []string{"test-jail-norecord", "other-prefix", "../x", "", "test-jail-missing"} {
		if _, err := b.Adopt(ctx, id, "o"); !errors.Is(err, sandbox.ErrNotFound) {
			t.Errorf("Adopt(%q) = %v, want ErrNotFound", id, err)
		}
	}
	if _, err := b.Adopt(ctx, "test-jail-garbage", "o"); err == nil || errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("garbage record: %v", err)
	}
}

func TestJailInventoryErrors(t *testing.T) {
	b := newTestBackend(t, testBinds)
	f := filepath.Join(b.tmp, "file")
	if err := os.WriteFile(f, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	b.tmp = f
	if _, err := b.List(context.Background(), "o"); err == nil {
		t.Fatal("unreadable temp dir must be an error")
	}
}

func TestJailCreateFailsWithoutOwnerRecord(t *testing.T) {
	b := newTestBackend(t, testBinds)
	orig := ownerRecordPath
	ownerRecordPath = func(dir string) string { return filepath.Join(dir, "missing", ownerFile) }
	t.Cleanup(func() { ownerRecordPath = orig })
	if _, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "n"}); err == nil {
		t.Fatal("Create must fail when the owner record can't be written")
	}
	if names, _ := inventory.Entries(b.tmp, b.prefix); len(names) != 0 {
		t.Fatalf("failed Create left %v", names)
	}
}
