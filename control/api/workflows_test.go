package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/bigbadbyte/runbox/control/store"
)

func withRegistry(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.srv.Workflows = store.NewMemory()
	return f
}

// A pushed workflow is stored under its content hash; pushing it again
// changes nothing; a run submitted by name runs the stored source.
func TestWorkflowPushAndSubmit(t *testing.T) {
	f := withRegistry(t)
	var v1 WorkflowJSON
	if code := f.do(t, writeTok, "PUT /api/v1/workflows/ci", WorkflowRequest{Source: wf}, &v1); code != http.StatusOK ||
		!v1.New || len(v1.Version) != 64 || v1.Name != "ci" || v1.Source != "" {
		t.Fatal(code, v1)
	}
	var again WorkflowJSON
	if f.do(t, writeTok, "PUT /api/v1/workflows/ci", WorkflowRequest{Source: wf}, &again); again.New || again.Version != v1.Version {
		t.Fatal("re-push:", again)
	}
	checkSubmitByName(t, f, v1.Version)
}

func checkSubmitByName(t *testing.T, f *fixture, version string) {
	t.Helper()
	var run RunJSON
	if code := f.do(t, writeTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci"}, &run); code != http.StatusCreated ||
		run.Version != version || run.Workflow != "ci" {
		t.Fatal("latest:", code, run)
	}
	pinned := SubmitRequest{Workflow: "ci", Version: version, Jobs: []string{"build"}}
	if code := f.do(t, writeTok, "POST /api/v1/runs", pinned, &run); code != http.StatusCreated || len(run.Jobs) != 1 {
		t.Fatal("pinned:", code, run)
	}
	stored, _ := f.srv.Store.GetRun(context.Background(), run.ID)
	if string(stored.Source) != wf {
		t.Fatal(string(stored.Source))
	}
}

func TestWorkflowReads(t *testing.T) {
	f := withRegistry(t)
	var v1, v2 WorkflowJSON
	f.do(t, writeTok, "PUT /api/v1/workflows/ci", WorkflowRequest{Source: wf}, &v1)
	f.clock = f.clock.Add(1)
	f.do(t, writeTok, "PUT /api/v1/workflows/ci", WorkflowRequest{Source: wf + "# v2\n"}, &v2)
	var list WorkflowList
	if code := f.do(t, readTok, "GET /api/v1/workflows?name=ci", nil, &list); code != http.StatusOK || len(list.Workflows) != 2 ||
		list.Workflows[0].Version != v2.Version || list.Workflows[0].Source != "" {
		t.Fatal(code, list)
	}
	var got WorkflowJSON
	if code := f.do(t, readTok, "GET /api/v1/workflows/ci", nil, &got); code != http.StatusOK || got.Version != v2.Version ||
		got.Source != wf+"# v2\n" {
		t.Fatal("latest:", code, got)
	}
	if f.do(t, readTok, "GET /api/v1/workflows/ci?version="+v1.Version, nil, &got); got.Source != wf {
		t.Fatal("pinned:", got)
	}
	var e Error
	if code := f.do(t, readTok, "GET /api/v1/workflows/zz", nil, &e); code != http.StatusNotFound {
		t.Fatal("unknown:", code, e)
	}
}

func TestWorkflowRefusals(t *testing.T) {
	f := withRegistry(t)
	var e Error
	for name, c := range map[string]struct {
		call string
		body any
		want int
	}{
		"bad source":       {"PUT /api/v1/workflows/ci", WorkflowRequest{Source: "jobs: 1"}, http.StatusBadRequest},
		"no source":        {"PUT /api/v1/workflows/ci", WorkflowRequest{}, http.StatusBadRequest},
		"bad body":         {"PUT /api/v1/workflows/ci", "{bad", http.StatusBadRequest},
		"bad name":         {"PUT /api/v1/workflows/.x", WorkflowRequest{Source: wf}, http.StatusBadRequest},
		"unregistered":     {"POST /api/v1/runs", SubmitRequest{Workflow: "ci"}, http.StatusNotFound},
		"source+version":   {"POST /api/v1/runs", SubmitRequest{Workflow: "ci", Source: wf, Version: "v"}, http.StatusBadRequest},
		"unknown version":  {"POST /api/v1/runs", SubmitRequest{Workflow: "ci", Version: "v"}, http.StatusNotFound},
		"get bad name":     {"GET /api/v1/workflows/.x", nil, http.StatusBadRequest},
		"submit bad name":  {"POST /api/v1/runs", SubmitRequest{Workflow: ".x"}, http.StatusBadRequest},
		"submit no source": {"POST /api/v1/runs", SubmitRequest{}, http.StatusBadRequest},
	} {
		if code := f.do(t, writeTok, c.call, c.body, &e); code != c.want {
			t.Errorf("%s: %d %+v", name, code, e)
		}
	}
	f.srv.Workflows = nil
	for _, call := range []string{"GET /api/v1/workflows", "GET /api/v1/workflows/ci", "PUT /api/v1/workflows/ci"} {
		if code := f.do(t, writeTok, call, WorkflowRequest{Source: wf}, &e); code != http.StatusNotFound || e.Code != "no-store" {
			t.Errorf("%s without a registry: %d %+v", call, code, e)
		}
	}
	if code := f.do(t, writeTok, "POST /api/v1/runs", SubmitRequest{Workflow: "ci"}, &e); code != http.StatusNotFound || e.Code != "no-store" {
		t.Error("submit by name without a registry:", code, e)
	}
}
