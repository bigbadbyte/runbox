package scaler

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/testutil"
)

// A backend without the optional abilities (rfc GHA-022): the scaler
// reports them as errors instead of type-switching on concrete backends.
func TestBackendWithoutOptionalAbilities(t *testing.T) {
	f := testutil.NewFake()
	s := New(Options{Profile: "default", ScaleSetName: "ci", MaxRunners: 1, NamePrefix: "gha-ci-",
		MaxLifetime: time.Hour, IdleTimeout: time.Hour}, &fakePool{}, testutil.Minimal{F: f})
	t.Cleanup(func() { s.Shutdown(context.Background(), true) })
	if _, err := s.volumeAttacher(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "runtime minimal can't attach per-job volumes") {
		t.Fatalf("attacher: %v", err)
	}
	if _, err := s.readFile(context.Background(), "x", "/run/gha-phases"); err == nil || !strings.Contains(err.Error(), "runtime minimal can't read runner files") {
		t.Fatalf("readFile: %v", err)
	}
	// with the full fake both abilities resolve
	s2 := New(Options{Profile: "default", ScaleSetName: "ci", MaxRunners: 1, NamePrefix: "gha-ci-",
		MaxLifetime: time.Hour, IdleTimeout: time.Hour}, &fakePool{}, f)
	t.Cleanup(func() { s2.Shutdown(context.Background(), true) })
	id, _ := f.Start(context.Background(), runtime.Spec{Name: "gha-ci-r1", Image: "img"})
	if _, err := s2.volumeAttacher(context.Background(), id); err != nil {
		t.Fatalf("fake attacher: %v", err)
	}
}
