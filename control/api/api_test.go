package api

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/store"
)

var update = flag.Bool("update", false, "rewrite testdata/openapi.json")

const (
	readTok  = "read-token"
	writeTok = "write-token"
	wf       = `on:
  workflow_dispatch:
    inputs: {env: {type: choice, options: [dev, prod], default: dev}}
concurrency: {group: "deploy-${{ inputs.env }}", cancel-in-progress: false}
jobs:
  build: {runs-on: x, steps: [{run: "true"}, {run: "true"}]}
  test: {runs-on: x, needs: build, steps: [{run: "true"}]}
`
)

type fixture struct {
	srv   *Server
	h     http.Handler
	clock time.Time
	n     int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{clock: time.Unix(1000, 0).UTC()}
	f.srv = &Server{
		Store: store.NewMemory(),
		Queue: sched.New(clockFunc(func() time.Time { return f.clock }), time.Minute),
		Auth: Tokens{
			HashToken(readTok):  {Name: "reader", Scopes: []Scope{ScopeRead}},
			HashToken(writeTok): {Name: "writer", Scopes: []Scope{ScopeRead, ScopeWrite}},
		},
		Now:   func() time.Time { return f.clock },
		NewID: func() string { f.n++; return fmt.Sprint("run", f.n) },
	}
	f.h = f.srv.Handler()
	return f
}

type clockFunc func() time.Time

func (c clockFunc) Now() time.Time { return c() }

// do sends a request and decodes the reply into out (if not nil).
// do sends "METHOD /path" with tok and body.
func (f *fixture) do(t *testing.T, tok, call string, body any, out any) int {
	t.Helper()
	method, path, _ := strings.Cut(call, " ")
	var rd io.Reader
	if s, ok := body.(string); ok {
		rd = strings.NewReader(s)
	} else if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req := httptest.NewRequest(method, path, rd)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("%s %s: content type %q", method, path, ct)
	}
	if out != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s %s: %v: %s", method, path, err, rec.Body)
		}
	}
	return rec.Code
}

func (f *fixture) submit(t *testing.T, req SubmitRequest) RunJSON {
	t.Helper()
	var run RunJSON
	if code := f.do(t, writeTok, "POST /api/v1/runs", req, &run); code != http.StatusCreated {
		t.Fatalf("submit: %d %+v", code, run)
	}
	return run
}

func TestOpenAPIGolden(t *testing.T) {
	got, err := json.MarshalIndent(OpenAPI(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	const golden = "testdata/openapi.json"
	if *update {
		_ = os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("OpenAPI differs from %s (go test -run TestOpenAPIGolden -update): %v", golden, err)
	}
	f := newFixture(t)
	var doc map[string]any
	if code := f.do(t, "", "GET /api/v1/openapi.json", nil, &doc); code != 200 || doc["openapi"] != "3.1.0" {
		t.Fatal(code, doc)
	}
}

func TestAuth(t *testing.T) {
	f := newFixture(t)
	for _, rt := range routes {
		if rt.Public {
			continue // TestHook*: a signature instead
		}
		path := strings.ReplaceAll(rt.Path, "{id}", "x")
		var e Error
		if code := f.do(t, "", rt.Method+" "+path, nil, &e); code != http.StatusUnauthorized || e.Error == "" {
			t.Errorf("%s %s no token: %d", rt.Method, path, code)
		}
		if code := f.do(t, "wrong", rt.Method+" "+path, nil, &e); code != http.StatusUnauthorized {
			t.Errorf("%s %s bad token: %d", rt.Method, path, code)
		}
		code := f.do(t, readTok, rt.Method+" "+path, nil, &e)
		if forbidden := code == http.StatusForbidden; forbidden != (rt.Scope != ScopeRead) {
			t.Errorf("%s %s read token: %d", rt.Method, path, code)
		}
	}
	req := httptest.NewRequest("GET", "/api/v1/runs", nil)
	req.Header.Set("Authorization", "Basic abc")
	if _, err := (Tokens{}).Authenticate(req); err != ErrUnauthenticated {
		t.Fatal(err)
	}
}
