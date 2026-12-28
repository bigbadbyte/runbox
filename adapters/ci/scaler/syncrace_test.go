package scaler

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// slowList runs during once, between taking the first list and returning it.
type slowList struct {
	Sandboxes
	used   atomic.Bool
	during func()
}

func (l *slowList) List(ctx context.Context, client string) ([]hub.SandboxInfo, error) {
	infos, err := l.Sandboxes.List(ctx, client)
	if l.used.CompareAndSwap(false, true) {
		l.during()
	}
	return infos, err
}

// A runner started while Sync lists the sandboxes stays tracked.
func TestSyncKeepsRunnersStartedMeanwhile(t *testing.T) {
	f := newFixture(t, nil)
	done := make(chan error, 1)
	sb := &slowList{Sandboxes: f.hub, during: func() {}}
	sc, err := New(f.opts, f.pool, sb)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	sb.during = func() {
		started := make(chan struct{})
		go func() { done <- sc.HandleEvent(bg, ci.Event{Demand: 2}); close(started) }()
		select {
		case <-started:
		case <-time.After(200 * time.Millisecond): // Sync holds the lock: the start waits for it
		}
	}
	if err := sc.Sync(bg); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if n, r := len(sc.Runners()), f.pool.revokes(); n != 2 || len(r) != 0 {
		t.Fatalf("%d runners tracked (hub has %d), revoked %v; want 2, none", n, f.hubCount(), r)
	}
}
