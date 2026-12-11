package transfer

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/store"
)

func TestStores(t *testing.T) {
	ctx := context.Background()
	s := Stores{Caches: store.CacheDir{Dir: t.TempDir()}, Packer: Local{}}
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(src+"/f", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if k, err := s.RestoreCache(ctx, "k-1", []string{"k-"}, []string{dst + "/f"}); k != "" || err != nil {
		t.Fatal("miss", k, err)
	}
	if err := s.SaveCache(ctx, "k-1", []string{src + "/f"}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveCache(ctx, "k-1", []string{src + "/f"}); !errors.Is(err, agent.ErrCacheExists) {
		t.Fatal(err)
	}
	if err := s.SaveCache(ctx, "k-2", []string{src + "/none"}); !errors.Is(err, agent.ErrCacheEmpty) {
		t.Fatal(err)
	}
	if k, err := s.RestoreCache(ctx, "k-2", []string{"k-"}, []string{dst + "/f"}); k != "k-1" || err != nil {
		t.Fatal(k, err)
	}
	if b, _ := os.ReadFile(dst + "/f"); string(b) != "x" {
		t.Fatal(string(b))
	}
	if err := s.SaveCache(ctx, "k-3", []string{"rel"}); err == nil || errors.Is(err, agent.ErrCacheEmpty) {
		t.Fatal("pack error", err)
	}
}

type badCaches struct{ restore io.ReadCloser }

func (b badCaches) Restore(context.Context, string, []string) (io.ReadCloser, string, error) {
	if b.restore != nil {
		return b.restore, "k", nil
	}
	return nil, "", errors.New("down")
}

func (badCaches) Save(_ context.Context, _ string, r io.Reader) error {
	return errors.New("full")
}

func TestStoresErrors(t *testing.T) {
	ctx := context.Background()
	f := t.TempDir() + "/f"
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := Stores{Caches: badCaches{}, Packer: Local{}}
	if _, err := s.RestoreCache(ctx, "k", nil, []string{f}); err == nil {
		t.Fatal("restore")
	}
	if err := s.SaveCache(ctx, "k", []string{f}); err == nil || err.Error() != "full" {
		t.Fatal(err)
	}
	s.Caches = badCaches{restore: io.NopCloser(&errReader{})}
	if _, err := s.RestoreCache(ctx, "k", nil, []string{f}); err == nil {
		t.Fatal("unpack")
	}
}

type errReader struct{}

func (*errReader) Read([]byte) (int, error) { return 0, errors.New("broken") }

func TestStoresArtifacts(t *testing.T) {
	ctx := context.Background()
	s := Stores{Artifacts: store.ArtifactDir{Dir: t.TempDir()}, Run: "r1", Packer: Local{}}
	if !s.Has(agent.StoreArtifacts) || s.Has(agent.StoreCaches) || strings.Join(s.Names(), ",") != "artifacts" {
		t.Fatal("has", s.Names())
	}
	src, dst := t.TempDir(), t.TempDir()
	if err := os.WriteFile(src+"/f", []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := s.PutArtifact(ctx, "a", src, []string{"f"}); err != nil {
		t.Fatal(err)
	}
	if err := s.PutArtifact(ctx, "a", src, []string{"f"}); !errors.Is(err, agent.ErrArtifactExists) {
		t.Fatal(err)
	}
	if err := s.PutArtifact(ctx, "b", src, []string{"none"}); err == nil {
		t.Fatal("pack error")
	}
	if err := s.PutArtifact(ctx, "a/b", src, []string{"f"}); err == nil {
		t.Fatal("bad name")
	}
	getArtifacts(t, s, dst)
}

func getArtifacts(t *testing.T, s Stores, dst string) {
	t.Helper()
	ctx := context.Background()
	if err := s.GetArtifact(ctx, "a", dst+"/dl"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst + "/dl/f"); string(b) != "x" {
		t.Fatal(string(b))
	}
	if err := s.GetArtifact(ctx, "none", dst); !errors.Is(err, agent.ErrArtifactNotFound) {
		t.Fatal(err)
	}
	if err := s.GetArtifact(ctx, "a/b", dst); err == nil {
		t.Fatal("bad name")
	}
	if names, err := s.ListArtifacts(ctx); err != nil || strings.Join(names, ",") != "a" {
		t.Fatal(names, err)
	}
	if err := (Stores{Artifacts: s.Artifacts, Run: "r1", Packer: Local{}}).GetArtifact(ctx, "a", "rel"); err == nil {
		t.Fatal("unpack")
	}
}

func TestStoresMissing(t *testing.T) {
	ctx := context.Background()
	var s Stores
	if len(s.Names()) != 0 || s.Has(agent.StoreCaches) {
		t.Fatal("names")
	}
	_, e1 := s.RestoreCache(ctx, "k", nil, nil)
	_, e2 := s.ListArtifacts(ctx)
	for i, err := range []error{e1, s.SaveCache(ctx, "k", nil), s.PutArtifact(ctx, "a", "/", nil), s.GetArtifact(ctx, "a", "/"), e2} {
		if err == nil || !strings.Contains(err.Error(), "no ") {
			t.Error(i, err)
		}
	}
}
