// Package sandboxtest holds test doubles for the sandbox module and the
// contract suite every driver must pass. It is imported only by tests.
package sandboxtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox"
)

// Handler runs one process for a fake sandbox.
type Handler func(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error)

// HostHandler runs the process on the host with os/exec, with p.Env as the
// complete environment. Good enough for contract tests of the fake; it
// provides no isolation.
func HostHandler(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
	if len(p.Args) == 0 {
		return sandbox.ExitStatus{}, fmt.Errorf("%w: no command", sandbox.ErrInvalidSpec)
	}
	cmd := exec.CommandContext(ctx, p.Args[0], p.Args[1:]...)
	cmd.Env, cmd.Stdin, cmd.Stdout, cmd.Stderr = p.Env, p.Stdin, p.Stdout, p.Stderr
	err := cmd.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return sandbox.ExitStatus{Code: ee.ExitCode()}, nil
	}
	if err != nil {
		return sandbox.ExitStatus{}, err
	}
	return sandbox.ExitStatus{Code: 0}, nil
}

// AllFeatures is every feature the fake backend honours by default.
var AllFeatures = sandbox.NewSet(
	sandbox.FeatureRootFSDir, sandbox.FeatureReadOnlyRoot, sandbox.FeatureInit, sandbox.FeatureMounts,
	sandbox.FeatureReadOnlyMounts, sandbox.FeatureMountsReceive, sandbox.FeatureNetworkHost, sandbox.FeatureNetworkNone,
	sandbox.FeatureLimitCPU, sandbox.FeatureLimitMemory, sandbox.FeatureLimitPids, sandbox.FeatureLimitFloors, sandbox.FeatureLimitIO, sandbox.FeatureLimitParent,
	sandbox.FeatureTmpfs, sandbox.FeatureShm, sandbox.FeatureReadOnlyPaths, sandbox.FeatureIDMap,
	sandbox.FeatureLabels, sandbox.FeatureStdin, sandbox.FeatureStderr, sandbox.FeatureExecFiles,
	sandbox.FeatureImage, sandbox.FeatureNetworkNamed, sandbox.FeatureDNS, sandbox.FeatureKeep,
	sandbox.FeatureImageInit, sandbox.FeatureNetworkShare, sandbox.FeatureHosts, sandbox.FeatureImageAuth,
)

// Backend is an in-memory sandbox.Backend. Its
// sandboxes survive as long as the Backend value, so a second Backend
// sharing the same Store simulates a restarted caller.
type Backend struct {
	BackendName  string
	Props        sandbox.PropertySet
	Feats        *sandbox.FeatureSet // nil = AllFeatures
	PreflightErr error
	CreateErr    error
	Handler      Handler // nil = HostHandler
	Store        *Store  // nil = a private store
	once         sync.Once
}

// Store is the fake "daemon state" shared by Backend values.
type Store struct {
	mu        sync.Mutex
	sandboxes map[string]*Sandbox
}

func (b *Backend) store() *Store {
	b.once.Do(func() {
		if b.Store == nil {
			b.Store = &Store{}
		}
	})
	return b.Store
}

// Sandbox returns the live sandbox id ("<owner>/<name>"), or nil.
func (s *Store) Sandbox(id string) *Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sb := s.sandboxes[id]; sb != nil && !sb.isRemoved() {
		return sb
	}
	return nil
}

// Name implements sandbox.Backend.
func (b *Backend) Name() string {
	if b.BackendName == "" {
		return "fake"
	}
	return b.BackendName
}

// Properties implements sandbox.Backend.
func (b *Backend) Properties() sandbox.PropertySet { return b.Props }

// Features implements sandbox.Backend.
func (b *Backend) Features() sandbox.FeatureSet {
	if b.Feats == nil {
		return AllFeatures
	}
	return *b.Feats
}

// Preflight implements sandbox.Backend.
func (b *Backend) Preflight(context.Context) error { return b.PreflightErr }

// Create implements sandbox.Backend.
func (b *Backend) Create(_ context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	if err := sandbox.CheckSpec(b, s); err != nil {
		return nil, err
	}
	if b.CreateErr != nil {
		return nil, b.CreateErr
	}
	st := b.store()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sandboxes == nil {
		st.sandboxes = map[string]*Sandbox{}
	}
	id := s.Owner + "/" + s.Name
	if old, ok := st.sandboxes[id]; ok && !old.isRemoved() {
		return nil, fmt.Errorf("%w: %s exists", sandbox.ErrInvalidSpec, id)
	}
	sb := &Sandbox{id: id, spec: s, backend: b, done: make(chan struct{})}
	st.sandboxes[id] = sb
	return sb, nil
}

// List implements sandbox.Inventory.
func (b *Backend) List(_ context.Context, owner string) ([]sandbox.Info, error) {
	st := b.store()
	st.mu.Lock()
	defer st.mu.Unlock()
	var out []sandbox.Info
	for _, sb := range st.sandboxes {
		if sb.spec.Owner != owner || sb.isRemoved() {
			continue
		}
		out = append(out, sandbox.Info{ID: sb.id, Owner: owner, Name: sb.spec.Name, Labels: sb.spec.Labels, Running: !sb.isStopped(), Held: sb.isHeld()})
	}
	return out, nil
}

// Adopt implements sandbox.Inventory.
func (b *Backend) Adopt(_ context.Context, id, owner string) (sandbox.Sandbox, error) {
	st := b.store()
	st.mu.Lock()
	defer st.mu.Unlock()
	sb, ok := st.sandboxes[id]
	if !ok || sb.isRemoved() {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, id)
	}
	if sb.spec.Owner != owner {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrForeign, id)
	}
	sb.SetHeld(false)
	return sb, nil
}

// Sandbox is a fake sandbox. Execs run through the backend's Handler.
type Sandbox struct {
	id      string
	spec    sandbox.Spec
	backend *Backend
	mu      sync.Mutex
	stopped bool
	removed bool
	held    bool
	done    chan struct{}
	// Execs records every process spec run (Args only), for assertions.
	Execs [][]string
	files map[string][]byte
}

// SetFile puts a file into the sandbox for ReadFile.
func (s *Sandbox) SetFile(path string, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	s.files[path] = append([]byte(nil), data...)
}

// ReadFile implements sandbox.FileReader: a file set with SetFile, else
// sandbox.ErrNotFound; a removed sandbox is sandbox.ErrRemoved.
func (s *Sandbox) ReadFile(_ context.Context, path string) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removed {
		return nil, sandbox.ErrRemoved
	}
	b, ok := s.files[path]
	if !ok {
		return nil, fmt.Errorf("%w: %s in %s", sandbox.ErrNotFound, path, s.id)
	}
	return append([]byte(nil), b...), nil
}

// FakePid is the init pid every running fake sandbox reports.
const FakePid = 4242

// InitPid implements sandbox.Pider: FakePid, or ErrRemoved / ErrStopped.
func (s *Sandbox) InitPid(context.Context) (int, error) {
	switch {
	case s.isRemoved():
		return 0, sandbox.ErrRemoved
	case s.isStopped():
		return 0, sandbox.ErrStopped
	}
	return FakePid, nil
}

// ID implements sandbox.Sandbox.
func (s *Sandbox) ID() string { return s.id }

// Spec returns the spec the sandbox was created with.
func (s *Sandbox) Spec() sandbox.Spec { return s.spec }

func (s *Sandbox) isRemoved() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.removed }
func (s *Sandbox) isStopped() bool { s.mu.Lock(); defer s.mu.Unlock(); return s.stopped }
func (s *Sandbox) isHeld() bool    { s.mu.Lock(); defer s.mu.Unlock(); return s.held }

// SetHeld marks the sandbox as held by another live process (Info.Held).
func (s *Sandbox) SetHeld(held bool) { s.mu.Lock(); s.held = held; s.mu.Unlock() }

// Exec implements sandbox.Sandbox.
func (s *Sandbox) Exec(ctx context.Context, p sandbox.ProcessSpec) (sandbox.Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.removed:
		return nil, sandbox.ErrRemoved
	case s.stopped:
		return nil, sandbox.ErrStopped
	}
	if err := sandbox.CheckFeatures(s.backend.Name(), s.backend.Features(), sandbox.ProcessFeatures(p)); err != nil {
		return nil, err
	}
	if len(p.Args) == 0 {
		return nil, fmt.Errorf("%w: no command", sandbox.ErrInvalidSpec)
	}
	s.Execs = append(s.Execs, append([]string(nil), p.Args...))
	h := s.backend.Handler
	if h == nil {
		h = HostHandler
	}
	return startProcess(ctx, h, p), nil
}

// Wait implements sandbox.Sandbox: it returns once the sandbox is stopped.
func (s *Sandbox) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	select {
	case <-s.done:
		return sandbox.ExitStatus{Code: 0}, nil
	case <-ctx.Done():
		return sandbox.ExitStatus{}, ctx.Err()
	}
}

// Stop implements sandbox.Sandbox.
func (s *Sandbox) Stop(context.Context, time.Duration) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.removed {
		return sandbox.ErrRemoved
	}
	if !s.stopped {
		s.stopped = true
		close(s.done)
	}
	return nil
}

// Remove implements sandbox.Sandbox; idempotent.
func (s *Sandbox) Remove(ctx context.Context) error {
	if !s.isRemoved() && !s.isStopped() {
		_ = s.Stop(ctx, 0)
	}
	s.mu.Lock()
	s.removed = true
	s.mu.Unlock()
	return nil
}

type process struct {
	done chan struct{}
	st   sandbox.ExitStatus
	err  error
}

func startProcess(ctx context.Context, h Handler, p sandbox.ProcessSpec) *process {
	if p.Stdout == nil {
		p.Stdout = &bytes.Buffer{}
	}
	if p.Stderr == nil {
		p.Stderr = &bytes.Buffer{}
	}
	pr := &process{done: make(chan struct{})}
	go func() {
		defer close(pr.done)
		pr.st, pr.err = h(ctx, p)
	}()
	return pr
}

// Wait implements sandbox.Process.
func (p *process) Wait(ctx context.Context) (sandbox.ExitStatus, error) {
	select {
	case <-p.done:
		return p.st, p.err
	case <-ctx.Done():
		return sandbox.ExitStatus{}, ctx.Err()
	}
}

// Signal implements sandbox.Process. The fake cannot signal; it reports so.
func (p *process) Signal(os.Signal) error { return fmt.Errorf("%w: signal", sandbox.ErrUnsupported) }
