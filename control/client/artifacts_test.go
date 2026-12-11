package client

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/sched"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

func TestArtifacts(t *testing.T) {
	user, work, srv := remote(t)
	srv.Artifacts = rstore.ArtifactDir{Dir: t.TempDir()}
	run, err := user.Submit(bg, api.SubmitRequest{Workflow: "ci", Source: wf})
	if err != nil {
		t.Fatal(err)
	}
	l, ok, err := work.Lease(bg, sched.Offer{Worker: "w", Labels: []string{sched.AnyLabel}})
	if err != nil || !ok {
		t.Fatal(ok, err)
	}
	if err := work.PutArtifact(bg, l, "out put.tar", strings.NewReader("data")); err != nil {
		t.Fatal(err)
	}
	if err := work.PutArtifact(bg, l, "out put.tar", strings.NewReader("x")); !errors.Is(err, rstore.ErrExists) {
		t.Fatal(err)
	}
	checkLeaseArtifacts(t, work, l)
	if names, err := user.Artifacts(bg, run.ID); err != nil || len(names) != 1 || names[0] != "out put.tar" {
		t.Fatal(names, err)
	}
	if got := readAll(t)(user.Artifact(bg, run.ID, "out put.tar")); got != "data" {
		t.Fatal(got)
	}
	if _, err := user.Artifact(bg, run.ID, "nope"); !errors.Is(err, rstore.ErrNotFound) {
		t.Fatal(err)
	}
	if err := (&Client{Base: "::"}).PutArtifact(bg, l, "a", nil); err == nil {
		t.Fatal("bad base")
	}
}

func checkLeaseArtifacts(t *testing.T, work *Client, l sched.Lease) {
	t.Helper()
	if names, err := work.LeaseArtifacts(bg, l); err != nil || len(names) != 1 {
		t.Fatal(names, err)
	}
	if got := readAll(t)(work.LeaseArtifact(bg, l, "out put.tar")); got != "data" {
		t.Fatal(got)
	}
}

func readAll(t *testing.T) func(io.ReadCloser, error) string {
	return func(rc io.ReadCloser, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		defer rc.Close()
		b, _ := io.ReadAll(rc)
		return string(b)
	}
}
