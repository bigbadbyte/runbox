package trigger

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/control/store"
)

// MaxChain is how many workflow_run firings may follow each other (as
// GitHub's limit): a run started by a chain this deep fires nothing.
const MaxChain = 3

// Chain fires `on: workflow_run` (type completed) for runbox's own runs:
// Ended (a store.OnEnd hook) queues each ended run; Run fires the
// registered workflows that follow it. As on GitHub, the follower runs
// trusted (with secrets) even when the run it follows was untrusted.
type Chain struct {
	Registry store.Workflows
	Submit   Submitter
	Queue    int         // 0: 256
	Report   func(error) // nil: dropped

	once sync.Once
	ch   chan store.Run
}

func (c *Chain) init() {
	c.once.Do(func() {
		size := c.Queue
		if size <= 0 {
			size = 256
		}
		c.ch = make(chan store.Run, size)
	})
}

// Ended queues r; a full queue drops it (reported): a run never waits.
func (c *Chain) Ended(r store.Run) {
	c.init()
	select {
	case c.ch <- r:
	default:
		c.report(fmt.Errorf("trigger: workflow_run queue full, run %s dropped", r.ID))
	}
}

// Run fires for queued runs until ctx ends.
func (c *Chain) Run(ctx context.Context) {
	c.init()
	for {
		select {
		case r := <-c.ch:
			if err := c.Fire(ctx, r); err != nil {
				c.report(fmt.Errorf("trigger: workflow_run after %s: %w", r.ID, err))
			}
		case <-ctx.Done():
			return
		}
	}
}

// Fire fires the workflows whose `on.workflow_run` matches ended run r.
func (c *Chain) Fire(ctx context.Context, r store.Run) error {
	depth, ref := chainOf(r.Payload)
	if depth >= MaxChain {
		return nil
	}
	e := Event{Name: "workflow_run", Delivery: r.ID, Action: "completed", Workflow: r.Workflow,
		HeadBranch: strings.TrimPrefix(ref, "refs/heads/"), Payload: chainPayload(r, depth+1, ref)}
	wfs, err := Newest(ctx, c.Registry, "")
	if err != nil {
		return err
	}
	for _, wf := range wfs {
		if !Matches(wf.Workflow, e) {
			continue
		}
		f := Fire{ID: runID("chain", r.ID, wf.Name), Workflow: wf.Name, Version: wf.Version, Event: e.Name, Payload: e.Payload}
		if err := fire(ctx, c.Submit, f); err != nil {
			return err
		}
	}
	return nil
}

func (c *Chain) report(err error) {
	if c.Report != nil {
		c.Report(err)
	}
}

// chainOf reads a run's chain depth and ref from its github payload.
func chainOf(payload []byte) (int, string) {
	var p struct {
		Chain int    `json:"runbox_chain"`
		Ref   string `json:"ref"`
	}
	_ = json.Unmarshal(payload, &p) // none or bad: depth 0, no ref
	return p.Chain, p.Ref
}

// conclusions are GitHub's names for the final run states.
var conclusions = map[store.State]string{store.Succeeded: "success", store.Failed: "failure",
	store.Cancelled: "cancelled", store.TimedOut: "timed_out"}

// chainPayload is the github context of a follower: github.event as
// GitHub's workflow_run delivery (action, workflow_run), the followed
// run's ref, and the chain depth.
func chainPayload(r store.Run, depth int, ref string) map[string]any {
	event := r.Event
	if event == "" {
		event = "workflow_dispatch"
	}
	wr := map[string]any{"id": r.ID, "name": r.Workflow, "event": event, "status": "completed",
		"conclusion": conclusions[r.State], "head_branch": strings.TrimPrefix(ref, "refs/heads/")}
	p := map[string]any{"event": map[string]any{"action": "completed", "workflow_run": wr}, "runbox_chain": depth}
	if ref != "" {
		p["ref"] = ref
	}
	return p
}
