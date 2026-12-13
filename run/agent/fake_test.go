package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

// script is what a fake process does: it gets the process (its env,
// stdout) and the host (to write file commands) and returns an exit code.
type script func(ctx context.Context, p Proc, h *fakeHost) (int, error)

// fakeHost keeps files in memory; a process runs the script registered
// under the text of the file it was given (the last argument), or under
// that argument when it names no file.
type fakeHost struct {
	mu       sync.Mutex
	files    map[string]string
	n        int
	scripts  map[string]script
	started  []Proc
	startErr error
	tempErr  error
	writeErr error
	readErr  error
	// dispatch, if set, picks the script by the process (nil: by file).
	dispatch func(p Proc) script
}

func newHost() *fakeHost { return &fakeHost{files: map[string]string{}, scripts: map[string]script{}} }

type fakeProc struct {
	code int
	err  error
}

func (p fakeProc) Wait() (int, error) { return p.code, p.err }

func (h *fakeHost) Start(ctx context.Context, p Proc) (Process, error) {
	if h.startErr != nil {
		return nil, h.startErr
	}
	h.mu.Lock()
	h.started = append(h.started, p)
	if h.dispatch != nil {
		if s := h.dispatch(p); s != nil {
			h.mu.Unlock()
			code, err := s(ctx, p, h)
			return fakeProc{code, err}, nil
		}
	}
	path := p.Args[len(p.Args)-1]
	text, isFile := h.files[path]
	if !isFile {
		text = path // e.g. docker run's image
	}
	h.mu.Unlock()
	s, ok := h.scripts[strings.TrimSpace(text)]
	if !ok {
		return nil, fmt.Errorf("no script %q", text)
	}
	code, err := s(ctx, p, h)
	return fakeProc{code, err}, nil
}

func (h *fakeHost) TempFile(pattern string) (string, error) {
	if h.tempErr != nil {
		return "", h.tempErr
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	p := fmt.Sprintf("/tmp/%d-%s", h.n, strings.Replace(pattern, "*", "x", 1))
	h.files[p] = ""
	return p, nil
}

func (h *fakeHost) ReadFile(path string) ([]byte, error) {
	if h.readErr != nil {
		return nil, h.readErr
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.files[path]
	if !ok {
		return nil, os.ErrNotExist
	}
	return []byte(s), nil
}

func (h *fakeHost) WriteFile(path string, data []byte) error {
	if h.writeErr != nil {
		return h.writeErr
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.files[path] = string(data)
	return nil
}

func (h *fakeHost) MkdirAll(path string) error {
	if strings.HasSuffix(path, "/fail") {
		return errBoom
	}
	return nil
}

func (h *fakeHost) Remove(path string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.files, path)
	return nil
}

// appendTo appends to the file a process's env variable names.
func (h *fakeHost) appendTo(p Proc, name, text string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, kv := range p.Env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			h.files[v] += text
		}
	}
}

func envOf(p Proc, name string) string {
	for _, kv := range p.Env {
		if k, v, _ := strings.Cut(kv, "="); k == name {
			return v
		}
	}
	return ""
}

func say(w io.Writer, lines ...string) {
	for _, l := range lines {
		fmt.Fprintln(w, l)
	}
}

// recorder is a Sink that keeps the events.
type recorder struct {
	mu     sync.Mutex
	events []Event
	err    error
}

func (r *recorder) Send(e Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, e)
	return r.err
}

func (r *recorder) of(typ string) []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Event
	for _, e := range r.events {
		if e.Type == typ {
			out = append(out, e)
		}
	}
	return out
}

// logs is every log line of a step.
func (r *recorder) logs(step int) string {
	var out []string
	for _, e := range r.of(EvLog) {
		if e.Step == step {
			out = append(out, e.Stream+":"+e.Text)
		}
	}
	return strings.Join(out, "\n")
}

// ends is "outcome/conclusion" per step.
func (r *recorder) ends() string {
	var out []string
	for _, e := range r.of(EvStepEnd) {
		out = append(out, e.Outcome+"/"+e.Conclusion)
	}
	return strings.Join(out, " ")
}

// runWorkflow parses src and runs its first job.
func runWorkflow(t *testing.T, ctx context.Context, src string, h *fakeHost, cfg Config) (Result, *recorder) {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	rec := &recorder{}
	cfg.Host, cfg.Sink = h, rec
	if cfg.Workdir == "" {
		cfg.Workdir = "/w"
	}
	return Run(ctx, cfg, Request{Workflow: w, Job: w.Jobs[0], Contexts: map[string]any{"github": map[string]any{"ref": "main"}}}), rec
}

// runWorkflowWith runs src's first job with contexts as the executor's.
func runWorkflowWith(t *testing.T, src string, h *fakeHost, contexts map[string]any) (Result, *recorder) {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	rec := &recorder{}
	return Run(context.Background(), Config{Host: h, Sink: rec, Workdir: "/w"}, Request{Workflow: w, Job: w.Jobs[0], Contexts: contexts}), rec
}

var errBoom = errors.New("boom")
