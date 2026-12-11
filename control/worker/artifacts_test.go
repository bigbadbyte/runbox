package worker

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/run/exec"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// TestJobArtifacts: a run's runner gets the run's artifacts through its
// lease, and only its own run's.
func TestJobArtifacts(t *testing.T) {
	f := newFixture(t, ok)
	f.w.Artifacts = ledger.Artifacts{Queue: f.q, Store: rstore.ArtifactDir{Dir: t.TempDir()}}
	inner := f.w.Runner
	var got []string
	f.w.Runner = func(j Job) (exec.Runner, error) {
		a := j.Artifacts
		if err := a.Put(bg, j.Run.ID, "x", strings.NewReader("data")); err != nil {
			t.Error(err)
		}
		rc, err := a.Get(bg, j.Run.ID, "x")
		if err == nil {
			b, _ := io.ReadAll(rc)
			rc.Close()
			got = append(got, string(b))
		}
		names, _ := a.List(bg, j.Run.ID)
		got = append(got, names...)
		_, e1 := a.Get(bg, "other", "x")
		_, e2 := a.List(bg, "other")
		for _, err := range []error{a.Put(bg, "other", "x", strings.NewReader("")), e1, e2} {
			if !errors.Is(err, rstore.ErrNotFound) {
				t.Error(err)
			}
		}
		return inner(j)
	}
	f.submit(t, "r1", wf)
	if ran, err := f.w.Once(context.Background()); !ran || err != nil {
		t.Fatal(ran, err)
	}
	if strings.Join(got, ",") != "data,x" {
		t.Fatal(got)
	}
}
