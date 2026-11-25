package sandboxtest

import (
	"context"
	"fmt"
	"maps"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Engine is an in-memory engine.Engine. Execs run through Handler. Its
// containers live as long as the value, so several backends sharing one
// Engine see each other's containers, like a shared daemon.
type Engine struct {
	Handler     Handler  // nil = HostHandler
	RuntimeList []string // Runtimes' answer
	// Errors injected per operation ("run", "inspect", "list", "stop",
	// "remove", "wait", "exec", "runtimes", "image").
	Errs map[string]error

	mu   sync.Mutex
	cs   map[string]*fakeContainer
	runs []engine.Container
	seq  int
}

var _ engine.Engine = (*Engine)(nil)

type fakeContainer struct {
	st   engine.State
	done chan struct{}
}

func (e *Engine) err(op string) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.Errs[op]
}

// Runs returns every container Run was asked for, in order.
func (e *Engine) Runs() []engine.Container {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]engine.Container(nil), e.runs...)
}

// Put adds a container as if someone else made it (a foreign container on
// a shared daemon); running controls its state.
func (e *Engine) Put(name string, labels map[string]string, running bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.put(name, labels, running)
}

// SetLabel changes one label of container name (a tampered container).
func (e *Engine) SetLabel(name, key, value string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if c, ok := e.cs[name]; ok {
		c.st.Labels[key] = value
	}
}

func (e *Engine) put(name string, labels map[string]string, running bool) *fakeContainer {
	if e.cs == nil {
		e.cs = map[string]*fakeContainer{}
	}
	e.seq++
	c := &fakeContainer{st: engine.State{ID: "c" + strconv.Itoa(e.seq), Name: name, Labels: maps.Clone(labels), Running: running},
		done: make(chan struct{})}
	if c.st.Labels == nil {
		c.st.Labels = map[string]string{}
	}
	if !running {
		close(c.done)
	}
	e.cs[name] = c
	return c
}

// find resolves a container by name or id; the caller holds e.mu.
func (e *Engine) find(ref string) (*fakeContainer, error) {
	if c, ok := e.cs[ref]; ok {
		return c, nil
	}
	for _, c := range e.cs {
		if c.st.ID == ref {
			return c, nil
		}
	}
	return nil, fmt.Errorf("%w: %s", engine.ErrNotFound, ref)
}

// Run implements engine.Engine.
func (e *Engine) Run(_ context.Context, c engine.Container) (string, error) {
	if err := e.err("run"); err != nil {
		return "", err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, ok := e.cs[c.Name]; ok {
		return "", fmt.Errorf("conflict: name %s in use", c.Name)
	}
	e.runs = append(e.runs, c)
	return e.put(c.Name, c.Labels, true).st.ID, nil
}

// Inspect implements engine.Engine.
func (e *Engine) Inspect(_ context.Context, id string) (engine.State, error) {
	if err := e.err("inspect"); err != nil {
		return engine.State{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	c, err := e.find(id)
	if err != nil {
		return engine.State{}, err
	}
	st := c.st
	st.Labels = maps.Clone(st.Labels)
	return st, nil
}

// List implements engine.Engine.
func (e *Engine) List(_ context.Context, match map[string]string) ([]engine.State, error) {
	if err := e.err("list"); err != nil {
		return nil, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []engine.State
	for _, c := range e.cs {
		if labelsMatch(c.st.Labels, match) {
			st := c.st
			st.Labels = maps.Clone(st.Labels)
			out = append(out, st)
		}
	}
	return out, nil
}

func labelsMatch(have, want map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

// Stop implements engine.Engine.
func (e *Engine) Stop(_ context.Context, id string, _ time.Duration) error {
	if err := e.err("stop"); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	c, err := e.find(id)
	if err != nil {
		return err
	}
	if c.st.Running {
		c.st.Running = false
		close(c.done)
	}
	return nil
}

// Remove implements engine.Engine.
func (e *Engine) Remove(ctx context.Context, id string) error {
	if err := e.err("remove"); err != nil {
		return err
	}
	if err := e.Stop(ctx, id, 0); err != nil {
		return err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	c, err := e.find(id)
	if err == nil {
		delete(e.cs, c.st.Name)
	}
	return err
}

// Wait implements engine.Engine.
func (e *Engine) Wait(ctx context.Context, id string) (int, error) {
	if err := e.err("wait"); err != nil {
		return 0, err
	}
	e.mu.Lock()
	c, err := e.find(id)
	e.mu.Unlock()
	if err != nil {
		return 0, err
	}
	select {
	case <-c.done:
		return 137, nil
	case <-ctx.Done():
		return 0, ctx.Err()
	}
}

// Exec implements engine.Engine.
func (e *Engine) Exec(ctx context.Context, id string, p engine.ExecSpec) (sandbox.Process, error) {
	if err := e.err("exec"); err != nil {
		return nil, err
	}
	e.mu.Lock()
	c, err := e.find(id)
	e.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if !c.st.Running {
		return nil, fmt.Errorf("container %s is not running", id)
	}
	h := e.Handler
	if h == nil {
		h = HostHandler
	}
	return startProcess(ctx, h, sandbox.ProcessSpec{Args: p.Args, Env: p.Env, Stdin: p.Stdin, Stdout: p.Stdout, Stderr: p.Stderr}), nil
}

// Runtimes implements engine.Engine.
func (e *Engine) Runtimes(context.Context) ([]string, error) {
	if err := e.err("runtimes"); err != nil {
		return nil, err
	}
	return append([]string(nil), e.RuntimeList...), nil
}

// EnsureImage implements engine.Engine.
func (e *Engine) EnsureImage(context.Context, string) error { return e.err("image") }

// EngineHarness drives Contract for an engine backend constructor over a
// fake Engine; a restart is a new backend over the same engine and state.
func EngineHarness(newBackend func(engine.Options) (*engine.Backend, error)) Harness {
	var opts engine.Options
	build := func(t *testing.T) sandbox.Backend {
		b, err := newBackend(opts)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	return Harness{
		New: func(t *testing.T) sandbox.Backend {
			opts = engine.Options{Engine: &Engine{}, Image: "test:1", StateDir: t.TempDir()}
			return build(t)
		},
		Restart: func(t *testing.T, _ sandbox.Backend) sandbox.Backend { return build(t) },
	}
}
