package docker

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/pkg/stdcopy"

	dockerclient "github.com/docker/docker/client"
)

// fakeEngine is a minimal Docker Engine API served by httptest (pattern
// from gha-scaleset). Handlers are keyed by "METHOD /path" with the /v1.xx
// prefix stripped; unknown routes get a 404, which the client maps to a
// NotFound error. Every request is recorded with its body.
type fakeEngine struct {
	mu       sync.Mutex
	reqs     []string
	bodies   map[string]string
	handlers map[string]http.HandlerFunc
}

var apiVersionPrefix = regexp.MustCompile(`^/v[0-9.]+`)

func newFakeEngine(t *testing.T) (*fakeEngine, *Docker) {
	t.Helper()
	for _, k := range []string{"DOCKER_HOST", "DOCKER_API_VERSION", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY"} {
		t.Setenv(k, "")
	}
	e := &fakeEngine{handlers: map[string]http.HandlerFunc{}, bodies: map[string]string{}}
	srv := httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(srv.Close)
	d, err := New(dockerclient.WithHost("tcp://"+srv.Listener.Addr().String()), dockerclient.WithVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return e, d
}

func (e *fakeEngine) serve(w http.ResponseWriter, r *http.Request) {
	p := apiVersionPrefix.ReplaceAllString(r.URL.Path, "")
	route := r.Method + " " + p
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	e.mu.Lock()
	e.reqs = append(e.reqs, route+"?"+r.URL.RawQuery)
	e.bodies[route] = string(body)
	h := e.handlers[route]
	e.mu.Unlock()
	if h == nil {
		writeErr(w, http.StatusNotFound, "No such container: "+p)
		return
	}
	h(w, r)
}

func (e *fakeEngine) on(route string, h http.HandlerFunc) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.handlers[route] = h
}

func (e *fakeEngine) onJSON(route string, v any) {
	e.on(route, func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, http.StatusOK, v) })
}

func (e *fakeEngine) onStatus(route string, code int) {
	e.on(route, func(w http.ResponseWriter, _ *http.Request) { writeErr(w, code, "boom") })
}

// onHijack answers route with a 101 upgrade and hands the raw connection
// to fn (the exec attach stream).
func (e *fakeEngine) onHijack(route string, fn func(conn net.Conn, rw *bufio.ReadWriter)) {
	e.on(route, func(w http.ResponseWriter, _ *http.Request) {
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer conn.Close()
		_, _ = rw.WriteString("HTTP/1.1 101 UPGRADED\r\nContent-Type: application/vnd.docker.multiplexed-stream\r\n" +
			"Connection: Upgrade\r\nUpgrade: tcp\r\n\r\n")
		_ = rw.Flush()
		fn(conn, rw)
	})
}

// body is the last request body of route.
func (e *fakeEngine) body(route string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.bodies[route]
}

// called reports whether a request matching "METHOD /path" was made, and
// its query.
func (e *fakeEngine) called(route string) (string, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.reqs {
		if q, ok := strings.CutPrefix(r, route+"?"); ok {
			return q, true
		}
	}
	return "", false
}

// frames writes stdout and stderr as multiplexed stream frames.
func frames(w io.Writer, stdout, stderr string) {
	if stdout != "" {
		_, _ = stdcopy.NewStdWriter(w, stdcopy.Stdout).Write([]byte(stdout))
	}
	if stderr != "" {
		_, _ = stdcopy.NewStdWriter(w, stdcopy.Stderr).Write([]byte(stderr))
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"message": msg})
}
