package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

func ended(id, wf string, st store.State, payload map[string]any) store.Run {
	b, _ := json.Marshal(payload)
	return store.Run{ID: id, Workflow: wf, State: st, Event: "push", Payload: b, Untrusted: true}
}

// A runbox run that ends fires the workflows following it, once per run;
// the follower is trusted and sees the run as github.event.workflow_run.
func TestChainFire(t *testing.T) {
	sub := &fakeSubmit{}
	c := &Chain{Registry: registry(t, map[string]string{
		"deploy": wfOn("  workflow_run: {workflows: [build], branches: [main]}"),
		"other":  wfOn("  workflow_run: {workflows: [lint]}"),
		"push":   onPush,
	}), Submit: sub}
	r := ended("run1", "build", store.Failed, map[string]any{"ref": "refs/heads/main"})
	for range 2 {
		if err := c.Fire(bg, r); err != nil {
			t.Fatal(err)
		}
	}
	if sub.count() != 1 {
		t.Fatalf("%+v", sub.fires)
	}
	checkFollower(t, sub.fires[0])
	if err := c.Fire(bg, ended("run2", "build", store.Succeeded, map[string]any{"ref": "refs/heads/dev"})); err != nil || sub.count() != 1 {
		t.Fatal("other branch fired", err)
	}
}

func checkFollower(t *testing.T, f Fire) {
	t.Helper()
	if f.Workflow != "deploy" || f.Event != "workflow_run" || f.Untrusted || f.Payload["ref"] != "refs/heads/main" ||
		f.Payload["runbox_chain"] != 1 {
		t.Fatalf("%+v", f)
	}
	wr := f.Payload["event"].(map[string]any)["workflow_run"].(map[string]any)
	if wr["conclusion"] != "failure" || wr["name"] != "build" || wr["head_branch"] != "main" {
		t.Fatalf("%+v", wr)
	}
}

// Chains stop at MaxChain; a dispatched run (no payload) counts as depth 0.
func TestChainDepth(t *testing.T) {
	sub := &fakeSubmit{}
	c := &Chain{Registry: registry(t, map[string]string{"next": wfOn("  workflow_run: {workflows: ['*']}")}), Submit: sub}
	_ = c.Fire(bg, ended("deep", "x", store.Succeeded, map[string]any{"runbox_chain": MaxChain}))
	if sub.count() != 0 {
		t.Fatal("chain too deep fired")
	}
	_ = c.Fire(bg, store.Run{ID: "plain", Workflow: "x", State: store.Cancelled})
	wr := sub.fires[0].Payload["event"].(map[string]any)["workflow_run"].(map[string]any)
	if sub.count() != 1 || wr["event"] != "workflow_dispatch" || wr["conclusion"] != "cancelled" {
		t.Fatalf("%+v", sub.fires)
	}
	if _, ok := sub.fires[0].Payload["ref"]; ok {
		t.Fatal("ref without one")
	}
}

type reports struct {
	mu   sync.Mutex
	errs []error
}

func (r *reports) add(err error) { r.mu.Lock(); r.errs = append(r.errs, err); r.mu.Unlock() }
func (r *reports) n() int        { r.mu.Lock(); defer r.mu.Unlock(); return len(r.errs) }

// Ended queues without blocking; Run fires in the background, reporting
// errors; a full queue drops (reported).
func TestChainRun(t *testing.T) {
	sub, rep := &fakeSubmit{}, &reports{}
	c := &Chain{Registry: registry(t, map[string]string{"next": wfOn("  workflow_run: {workflows: [a]}")}), Submit: sub,
		Queue: 1, Report: rep.add}
	c.Ended(ended("r1", "a", store.Succeeded, nil))
	c.Ended(ended("r2", "a", store.Succeeded, nil))
	if rep.n() != 1 || !strings.Contains(rep.errs[0].Error(), "queue full") {
		t.Fatal(rep.errs)
	}
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); c.Run(ctx) }()
	waitFor(t, func() bool { return sub.count() == 1 })
	sub.mu.Lock()
	sub.err = errors.New("full")
	sub.mu.Unlock()
	c.Ended(ended("r3", "a", store.Succeeded, nil))
	waitFor(t, func() bool { return rep.n() == 2 })
	cancel()
	<-done
	(&Chain{}).report(errors.New("nobody listens"))
}

func TestChainRegistryError(t *testing.T) {
	c := &Chain{Registry: failingReg{}, Submit: &fakeSubmit{}}
	if err := c.Fire(bg, store.Run{ID: "x"}); err == nil {
		t.Fatal("registry error dropped")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500 && !ok(); i++ {
		time.Sleep(2 * time.Millisecond)
	}
	if !ok() {
		t.Fatal("timed out")
	}
}
