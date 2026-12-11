package client

import (
	"errors"
	"testing"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/store"
)

// A pushed workflow lists, reads back (newest or pinned) and submits by name.
func TestWorkflows(t *testing.T) {
	c, srv := setup(t)
	srv.Workflows = store.NewMemory()
	v1, err := c.PushWorkflow(bg, "ci", wf)
	if err != nil || !v1.New || v1.Name != "ci" || len(v1.Version) != 64 {
		t.Fatal(v1, err)
	}
	if again, err := c.PushWorkflow(bg, "ci", wf); err != nil || again.New || again.Version != v1.Version {
		t.Fatal("re-push:", again, err)
	}
	v2, _ := c.PushWorkflow(bg, "ci", wf+"# v2\n")
	if ws, err := c.Workflows(bg, "ci"); err != nil || len(ws) != 2 {
		t.Fatal(ws, err)
	}
	if ws, err := c.Workflows(bg, ""); err != nil || len(ws) != 2 {
		t.Fatal("all:", ws, err)
	}
	checkReads(t, c, v1.Version, v2.Version)
}

func checkReads(t *testing.T, c *Client, v1, v2 string) {
	t.Helper()
	if got, err := c.Workflow(bg, "ci", ""); err != nil || got.Version != v2 {
		t.Fatal("newest:", got, err)
	}
	if got, err := c.Workflow(bg, "ci", v1); err != nil || got.Source != wf {
		t.Fatal("pinned:", got, err)
	}
	if run, err := c.Submit(bg, api.SubmitRequest{Workflow: "ci", Version: v1}); err != nil || run.Version != v1 {
		t.Fatal("submit:", run, err)
	}
	var e *Error
	if _, err := c.Workflow(bg, "zz", ""); !errors.As(err, &e) || e.Status != 404 {
		t.Fatal("unknown:", err)
	}
}
