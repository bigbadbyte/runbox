package sandboxtest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

// broken wraps the fake with faults, so each contract clause can be shown to
// catch the bug it exists for.
type broken struct {
	*Backend
	feats       *sandbox.FeatureSet // reported features (inner keeps AllFeatures)
	acceptAll   bool                // Create skips validation
	emptyID     bool
	removeErr   int // Remove fails from this call number on (0 = never)
	execAfterRm bool
	listErr     error
	listAll     bool // List ignores owner
	listHeld    bool // List reports every sandbox held
	adoptAny    bool // Adopt succeeds for any id
	adoptErr    error
}

func (b *broken) Features() sandbox.FeatureSet {
	if b.feats != nil {
		return *b.feats
	}
	return b.Backend.Features()
}

func (b *broken) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	if b.acceptAll {
		return &brokenSandbox{Sandbox: &Sandbox{id: "x", backend: b.Backend, done: make(chan struct{})}, b: b}, nil
	}
	sb, err := b.Backend.Create(ctx, s)
	if err != nil {
		return nil, err
	}
	return &brokenSandbox{Sandbox: sb.(*Sandbox), b: b}, nil
}

func (b *broken) List(ctx context.Context, owner string) ([]sandbox.Info, error) {
	if b.listErr != nil {
		return nil, b.listErr
	}
	if b.listAll {
		a, _ := b.Backend.List(ctx, "owner-a")
		o, _ := b.Backend.List(ctx, "owner-b")
		return append(a, o...), nil
	}
	infos, err := b.Backend.List(ctx, owner)
	for i := range infos {
		infos[i].Held = infos[i].Held || b.listHeld
	}
	return infos, err
}

func (b *broken) Adopt(ctx context.Context, id, owner string) (sandbox.Sandbox, error) {
	if b.adoptErr != nil {
		return nil, b.adoptErr
	}
	if b.adoptAny {
		return &Sandbox{id: id}, nil
	}
	return b.Backend.Adopt(ctx, id, owner)
}

type brokenSandbox struct {
	*Sandbox
	b       *broken
	removes int
}

func (s *brokenSandbox) ID() string {
	if s.b.emptyID {
		return ""
	}
	return s.Sandbox.ID()
}

func (s *brokenSandbox) Remove(ctx context.Context) error {
	s.removes++
	if s.b.removeErr > 0 && s.removes >= s.b.removeErr {
		return errors.New("remove failed")
	}
	return s.Sandbox.Remove(ctx)
}

func (s *brokenSandbox) Exec(ctx context.Context, p sandbox.ProcessSpec) (sandbox.Process, error) {
	if s.b.execAfterRm {
		return startProcess(ctx, HostHandler, p), nil
	}
	if s.b.feats != nil && !s.b.feats.Has(sandbox.FeatureStderr) {
		p.Stderr = nil
	}
	return s.Sandbox.Exec(ctx, p)
}

func handler(out, errOut string, code int, err error) Handler {
	return func(_ context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		_, _ = io.WriteString(p.Stdout, out)
		_, _ = io.WriteString(p.Stderr, errOut)
		return sandbox.ExitStatus{Code: code}, err
	}
}

func harnessFor(b *broken) Harness {
	return Harness{New: func(*testing.T) sandbox.Backend { return b }}
}

func TestClausesCatchBrokenBackends(t *testing.T) {
	noStderr := sandbox.NewSet(sandbox.FeatureNetworkNone)
	all := AllFeatures
	cases := []struct {
		name  string
		check check
		b     *broken
		want  string
	}{
		{"exec/create", checkExec, &broken{Backend: &Backend{CreateErr: errors.New("boom")}}, "Create("},
		{"exec/id", checkExec, &broken{Backend: &Backend{}, emptyID: true}, "ID must not be empty"},
		{"exec/run", checkExec, &broken{Backend: &Backend{Handler: handler("", "", 0, errors.New("x"))}}, "Run:"},
		{"exec/output", checkExec, &broken{Backend: &Backend{Handler: handler("nope", "", 0, nil)}}, "want contract-ok/3"},
		{"stderr/create", checkStderr, &broken{Backend: &Backend{CreateErr: errors.New("boom")}}, "Create("},
		{"stderr/accepts", checkStderr, &broken{Backend: &Backend{}, feats: &noStderr}, "must reject a separate stderr"},
		{"stderr/run", checkStderr, &broken{Backend: &Backend{Handler: handler("", "", 0, errors.New("x"))}}, "Run:"},
		{"stderr/output", checkStderr, &broken{Backend: &Backend{Handler: handler("out\nerr", "", 0, nil)}}, "stdout="},
		{"unsupported/accepts", checkUnsupported, &broken{Backend: &Backend{}, feats: &noStderr}, "must be rejected naming it"},
		{"unsupported/none", checkUnsupported, &broken{Backend: &Backend{}, feats: &all}, "not applicable"},
		{"invalid/accepts", checkInvalid, &broken{Backend: &Backend{}, acceptAll: true}, "ErrInvalidSpec"},
		{"remove/create", checkRemove, &broken{Backend: &Backend{CreateErr: errors.New("boom")}}, "Create("},
		{"remove/first", checkRemove, &broken{Backend: &Backend{}, removeErr: 1}, "Remove: remove failed"},
		{"remove/second", checkRemove, &broken{Backend: &Backend{}, removeErr: 2}, "second Remove"},
		{"remove/exec", checkRemove, &broken{Backend: &Backend{}, execAfterRm: true}, "Exec after Remove"},
		{"inventory/create", checkInventory, &broken{Backend: &Backend{CreateErr: errors.New("boom")}}, "Create("},
		{"inventory/list", checkInventory, &broken{Backend: &Backend{}, listErr: errors.New("x")}, "List:"},
		{"inventory/foreign", checkInventory, &broken{Backend: &Backend{}, listAll: true}, "must hold"},
		{"inventory/held", checkInventory, &broken{Backend: &Backend{}, listHeld: true}, "must not be Held"},
		{"inventory/adopt", checkInventory, &broken{Backend: &Backend{}, adoptAny: true}, "ErrForeign"},
		{"inventory/own", checkInventory, &broken{Backend: &Backend{}, adoptErr: fmt.Errorf("%w", sandbox.ErrForeign)}, "ErrNotFound"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := c.check(t, harnessFor(c.b))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("want error containing %q, got %v", c.want, err)
			}
		})
	}
}

// A backend that fails only the second create (the other owner's sandbox)
// and one whose Adopt of its own sandbox fails.
func TestInventoryClauseLateFailures(t *testing.T) {
	inner := &Backend{}
	calls := 0
	b := &countingBackend{Backend: inner, failAt: 2, calls: &calls}
	if err := checkInventory(t, Harness{New: func(*testing.T) sandbox.Backend { return b }}); err == nil || !strings.Contains(err.Error(), "Create(owner-b") {
		t.Fatalf("second create failure: %v", err)
	}
	own := &ownAdoptFails{Backend: &Backend{}}
	if err := checkInventory(t, Harness{New: func(*testing.T) sandbox.Backend { return own }}); err == nil || !strings.Contains(err.Error(), "Adopt(own)") {
		t.Fatalf("own adopt failure: %v", err)
	}
}

type countingBackend struct {
	*Backend
	failAt int
	calls  *int
}

func (b *countingBackend) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	*b.calls++
	if *b.calls == b.failAt {
		return nil, errors.New("boom")
	}
	return b.Backend.Create(ctx, s)
}

type ownAdoptFails struct{ *Backend }

func (b *ownAdoptFails) Adopt(ctx context.Context, id, owner string) (sandbox.Sandbox, error) {
	if strings.HasPrefix(id, owner+"/") {
		return nil, errors.New("cannot adopt")
	}
	return b.Backend.Adopt(ctx, id, owner)
}

// Inventory is required (Q5): the clause never skips, and it adopts through
// the restarted backend.
func TestContractInventoryUsesRestart(t *testing.T) {
	st := &Store{}
	restarted := false
	err := checkInventory(t, Harness{
		New: func(*testing.T) sandbox.Backend { return &Backend{Store: st} },
		Restart: func(_ *testing.T, _ sandbox.Backend) sandbox.Backend {
			restarted = true
			return &Backend{Store: st}
		},
	})
	if err != nil || !restarted {
		t.Fatalf("err %v, restarted %v", err, restarted)
	}
}
