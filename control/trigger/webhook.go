package trigger

import (
	"context"
	"errors"
	"net/http"

	"github.com/bigbadbyte/runbox/control/store"
)

// ErrUnknownForge: /api/v1/hooks/{forge} names no registered forge.
var ErrUnknownForge = errors.New("trigger: unknown forge")

// Webhooks fires registered workflows on forge deliveries.
type Webhooks struct {
	Hooks    Hooks
	Registry store.Workflows
	Submit   Submitter
}

// Deliver verifies a delivery against the configured hooks of forge, then
// fires each workflow (of the hook's) whose `on:` matches one of its
// events. It returns the run IDs; a redelivery returns the same IDs and
// fires nothing new. Fork pull requests run untrusted.
func (w Webhooks) Deliver(ctx context.Context, forge string, h http.Header, body []byte) ([]string, error) {
	f, ok := forgeNamed(forge)
	if !ok {
		return nil, ErrUnknownForge
	}
	hooks, err := w.Hooks.Hooks(ctx)
	if err != nil {
		return nil, err
	}
	name, hook, err := verified(hooks, forge, f, h, body)
	if err != nil {
		return nil, err
	}
	events, err := f.Parse(h, body)
	if err != nil {
		return nil, err
	}
	wfs, err := w.workflows(ctx, hook)
	if err != nil {
		return nil, err
	}
	ids := []string{}
	for _, e := range events {
		for _, wf := range wfs {
			if !Matches(wf.Workflow, e) {
				continue
			}
			fr := Fire{ID: runID("hook", name, e.Delivery, e.Name, wf.Name), Workflow: wf.Name, Version: wf.Version, Event: e.Name,
				Payload: e.Payload, Untrusted: e.Fork}
			if err := fire(ctx, w.Submit, fr); err != nil {
				return ids, err
			}
			ids = append(ids, fr.ID)
		}
	}
	return ids, nil
}

// workflows are the newest versions of the hook's workflows (all: none named).
func (w Webhooks) workflows(ctx context.Context, hook Hook) ([]Registered, error) {
	if len(hook.Workflows) == 0 {
		return Newest(ctx, w.Registry, "")
	}
	var out []Registered
	for _, n := range hook.Workflows {
		rs, err := Newest(ctx, w.Registry, n)
		if err != nil {
			return nil, err
		}
		out = append(out, rs...)
	}
	return out, nil
}
