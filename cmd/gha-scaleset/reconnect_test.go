package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/ci"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

// flappyPool: each Run delivers demand=1 and a JobStarted for the first runner,
// then fails (session drop) until the last session, which blocks until ctx ends.
type flappyPool struct {
	mu       sync.Mutex
	rt       *runtime.Fake
	sessions int
	drops    int // sessions that fail
	n        int
}

func (f *flappyPool) Info() ci.PoolInfo                      { return ci.PoolInfo{} }
func (f *flappyPool) Accept(context.Context, []string) error { return nil }
func (f *flappyPool) Revoke(context.Context, string) error   { return nil }
func (f *flappyPool) Delete(context.Context) error           { return nil }
func (f *flappyPool) Register(_ context.Context, name string) (ci.Registration, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n++
	return ci.Registration{ID: name, Env: map[string]string{"X": "y"}}, nil
}
func (f *flappyPool) Run(ctx context.Context, h ci.Handler) error {
	f.mu.Lock()
	f.sessions++
	n := f.sessions
	f.mu.Unlock()
	if err := h.HandleEvent(ctx, ci.Event{Demand: 1}); err != nil {
		return err
	}
	if len(f.rt.Started) > 0 {
		_ = h.HandleEvent(ctx, ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: f.rt.Started[0].Name}}})
	}
	if n <= f.drops {
		return errors.New("session dropped")
	}
	<-ctx.Done()
	return ctx.Err()
}

// The real daemon loop (runProfile): session drops while a job runs must not
// add budget slots or start extra runners (rfc GHA-004).
func TestRunProfileReconnectsKeepBudget(t *testing.T) {
	sessionBackoff = time.Millisecond
	t.Cleanup(func() { sessionBackoff = 5 * time.Second })
	rt := runtime.NewFake()
	pool := &flappyPool{rt: rt, drops: 3}
	budget := scaler.NewBudget(1)
	var p config.Profile
	p.ID = "default"
	p.Config = config.Default()
	p.Config.Name = "ci"
	p.Config.MaxRunners = 1
	p.Config.Run.NamePrefix = "gha-default-"
	p.Config.Volumes = config.VolumesConfig{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- runProfile(ctx, rt, p, pool, slog.New(slog.DiscardHandler), budget, nil, nil, false, false, nil)
	}()
	deadline := time.After(5 * time.Second)
	for {
		pool.mu.Lock()
		s := pool.sessions
		pool.mu.Unlock()
		if s >= 4 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("only %d sessions", s)
		case <-time.After(5 * time.Millisecond):
		}
	}
	if rt.Count() != 1 || budget.Used() != 1 {
		t.Fatalf("after 3 session drops: containers=%d budget=%d, want 1/1", rt.Count(), budget.Used())
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("runProfile: %v", err)
	}
	if rt.Count() != 1 {
		t.Fatalf("busy runner must survive shutdown, containers=%d", rt.Count())
	}
}
