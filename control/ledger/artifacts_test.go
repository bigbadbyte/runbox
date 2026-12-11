package ledger

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/sched"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

func TestArtifacts(t *testing.T) {
	l, lease := setup(t)
	a := Artifacts{Queue: l.Queue, Store: rstore.ArtifactDir{Dir: t.TempDir()}}
	if err := a.PutArtifact(bg, lease, "x", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	rc, err := a.LeaseArtifact(bg, lease, "x")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	rc.Close()
	if names, err := a.LeaseArtifacts(bg, lease); string(b) != "data" || err != nil || strings.Join(names, ",") != "x" {
		t.Fatal(string(b), names, err)
	}
	stale := lease
	stale.Attempt++
	_, e1 := a.LeaseArtifact(bg, stale, "x")
	_, e2 := a.LeaseArtifacts(bg, stale)
	for i, err := range []error{a.PutArtifact(bg, stale, "y", strings.NewReader("")), e1, e2} {
		if !errors.Is(err, sched.ErrStale) {
			t.Error(i, err)
		}
	}
}
