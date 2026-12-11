package api

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	rstore "github.com/bigbadbyte/runbox/run/store"
)

func artifactFixture(t *testing.T) *fixture {
	t.Helper()
	f := poolFixture(t)
	f.srv.Artifacts = rstore.ArtifactDir{Dir: t.TempDir()}
	f.srv.MaxArtifact = 8
	f.h = f.srv.Handler()
	return f
}

// bytes sends a request and returns the reply's status and body as bytes.
func (f *fixture) bytes(tok, call, body string) (int, string) {
	method, path, _ := strings.Cut(call, " ")
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+tok)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// The lease holder stores and reads its run's artifacts; readers download
// them; names are written once.
func TestArtifacts(t *testing.T) {
	f := artifactFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	q := LeaseQuery(f.leaseRun(t).Lease())
	if code, _ := f.bytes(workTok, "PUT /api/v1/worker/artifacts/dist.tar?"+q, "bytes"); code != 201 {
		t.Fatal(code)
	}
	if code, body := f.bytes(workTok, "PUT /api/v1/worker/artifacts/dist.tar?"+q, "again"); code != 409 || !strings.Contains(body, "artifact-exists") {
		t.Fatal(code, body)
	}
	if code, body := f.bytes(workTok, "GET /api/v1/worker/artifacts/dist.tar?"+q, ""); code != 200 || body != "bytes" {
		t.Fatal(code, body)
	}
	checkRunArtifacts(t, f, run.ID, q)
}

// checkRunArtifacts: the worker and a reader see the stored artifact.
func checkRunArtifacts(t *testing.T, f *fixture, id, q string) {
	t.Helper()
	var list ArtifactList
	if code := f.do(t, workTok, "GET /api/v1/worker/artifacts?"+q, nil, &list); code != 200 || len(list.Artifacts) != 1 {
		t.Fatal(code, list)
	}
	if code := f.do(t, readTok, "GET /api/v1/runs/"+id+"/artifacts", nil, &list); code != 200 || list.Artifacts[0] != "dist.tar" {
		t.Fatal(code, list)
	}
	if code, body := f.bytes(readTok, "GET /api/v1/runs/"+id+"/artifacts/dist.tar", ""); code != 200 || body != "bytes" {
		t.Fatal(code, body)
	}
	for call, want := range map[string]int{
		"GET /api/v1/runs/" + id + "/artifacts/nope": 404,
		"GET /api/v1/runs/zz/artifacts":              404,
		"GET /api/v1/runs/zz/artifacts/dist.tar":     404,
	} {
		if code, _ := f.bytes(readTok, call, ""); code != want {
			t.Error(call, code)
		}
	}
}

// Uploads are capped, names checked, and a lease must be the run's
// current one, held by the caller.
func TestArtifactRefusals(t *testing.T) {
	f := artifactFixture(t)
	f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	l := f.leaseRun(t).Lease()
	q := LeaseQuery(l)
	stale := l
	stale.Attempt++
	reg := f.register(t, "r1", "x")
	for name, c := range map[string]struct {
		tok, call, body string
		code            int
		says            string
	}{
		"too big":   {workTok, "PUT /api/v1/worker/artifacts/a?" + q, "123456789", 400, "larger than 8"},
		"bad name":  {workTok, "PUT /api/v1/worker/artifacts/.tmp-a?" + q, "", 400, "bad-artifact-name"},
		"no lease":  {workTok, "PUT /api/v1/worker/artifacts/a", "", 400, "want the lease"},
		"stale":     {workTok, "PUT /api/v1/worker/artifacts/a?" + LeaseQuery(stale), "", 409, "stale"},
		"not mine":  {reg.Token, "GET /api/v1/worker/artifacts?" + q, "", 403, "forbidden"},
		"reader":    {readTok, "GET /api/v1/worker/artifacts?" + q, "", 403, "forbidden"},
		"no object": {workTok, "GET /api/v1/worker/artifacts/b?" + q, "", 404, "no-artifact"},
	} {
		if code, body := f.bytes(c.tok, c.call, c.body); code != c.code || !strings.Contains(body, c.says) {
			t.Error(name, code, body)
		}
	}
}

// Without an artifact store every artifact endpoint answers 404 no-store.
func TestNoArtifactStore(t *testing.T) {
	f := workFixture(t)
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	q := LeaseQuery(f.leaseRun(t).Lease())
	for _, c := range [][2]string{{workTok, "PUT /api/v1/worker/artifacts/a?" + q}, {workTok, "GET /api/v1/worker/artifacts?" + q},
		{workTok, "GET /api/v1/worker/artifacts/a?" + q}, {readTok, "GET /api/v1/runs/" + run.ID + "/artifacts"},
		{readTok, "GET /api/v1/runs/" + run.ID + "/artifacts/a"}} {
		if code, body := f.bytes(c[0], c[1], ""); code != 404 || !strings.Contains(body, "no-store") {
			t.Error(c[1], code, body)
		}
	}
}

// failingArtifacts fails every call.
type failingArtifacts struct{}

func (failingArtifacts) Put(context.Context, string, string, io.Reader) error { return errDisk }
func (failingArtifacts) Get(context.Context, string, string) (io.ReadCloser, error) {
	return nil, errDisk
}
func (failingArtifacts) List(context.Context, string) ([]string, error) { return nil, errDisk }

func TestArtifactStoreFails(t *testing.T) {
	f := workFixture(t)
	f.srv.Artifacts = failingArtifacts{}
	f.h = f.srv.Handler()
	run := f.submit(t, SubmitRequest{Workflow: "ci", Source: wf})
	q := LeaseQuery(f.leaseRun(t).Lease())
	for _, c := range [][2]string{{workTok, "PUT /api/v1/worker/artifacts/a?" + q}, {workTok, "GET /api/v1/worker/artifacts?" + q},
		{readTok, "GET /api/v1/runs/" + run.ID + "/artifacts/a"}} {
		if code, _ := f.bytes(c[0], c[1], "x"); code != 500 {
			t.Error(c[1], code)
		}
	}
}
