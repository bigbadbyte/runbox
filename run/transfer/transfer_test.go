package transfer

import (
	"context"
	"errors"
	"io"
	"os"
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
