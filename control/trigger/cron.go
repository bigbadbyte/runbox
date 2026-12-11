package trigger

import (
	"context"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/spec"
)

// maxCatchUp bounds the minutes a late check still fires (a stalled or
// suspended server doesn't fire a day of missed slots at once).
const maxCatchUp = 60

// Cron fires the `on.schedule` of each registered workflow's newest
// version, once per matching minute (UTC). A slot's run ID is derived from
// the workflow, the cron line and the minute, so a restarted server doesn't
// fire it again; slots missed while it was down are skipped (as GitHub's).
type Cron struct {
	Registry store.Workflows
	Submit   Submitter
	Now      func() time.Time // nil: time.Now
	Every    time.Duration    // how often to check (0: 10s)
	Report   func(error)      // nil: dropped
	last     time.Time        // the last minute checked
}

// Run checks until ctx is done.
func (c *Cron) Run(ctx context.Context) {
	every := c.Every
	if every <= 0 {
		every = 10 * time.Second
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if err := c.Check(ctx); err != nil && c.Report != nil {
			c.Report(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// Check fires the minutes since the last check up to now (the first check:
// this minute only).
func (c *Cron) Check(ctx context.Context) error {
	now := c.now().UTC().Truncate(time.Minute)
	from := c.last.Add(time.Minute)
	if c.last.IsZero() || now.Sub(from) >= maxCatchUp*time.Minute {
		from = now
	}
	if now.Before(from) {
		return nil
	}
	wfs, err := Newest(ctx, c.Registry, "")
	if err != nil {
		return err
	}
	for m := from; !m.After(now); m = m.Add(time.Minute) {
		if err := c.fireAt(ctx, wfs, m); err != nil {
			return err
		}
		c.last = m
	}
	return nil
}

func (c *Cron) fireAt(ctx context.Context, wfs []Registered, m time.Time) error {
	for _, w := range wfs {
		for _, line := range cronLines(w.Workflow) {
			cr, err := spec.ParseCron(line)
			if err != nil || !cr.Matches(m) {
				continue
			}
			f := Fire{ID: runID("cron", w.Name, line, m.Format(time.RFC3339)), Workflow: w.Name, Version: w.Version,
				Event: "schedule", Payload: map[string]any{"event": map[string]any{"schedule": line}}}
			if err := fire(ctx, c.Submit, f); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Cron) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

// cronLines are the cron lines of wf's `on.schedule`.
func cronLines(wf *spec.Workflow) []string {
	var out []string
	for _, t := range wf.On {
		if s, ok := t.Config.(*spec.Schedule); ok {
			for _, l := range s.Cron {
				out = append(out, l.Value)
			}
		}
	}
	return out
}
