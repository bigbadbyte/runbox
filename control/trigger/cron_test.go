package trigger

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

var bg = context.Background()

const (
	hourly = `on:
  schedule: [{cron: "0 * * * *"}, {cron: "*/30 * * * *"}]
jobs:
  a: {runs-on: x, steps: [{run: "true"}]}
`
	onPush = `on:
  push: {branches: [main]}
jobs:
  a: {runs-on: x, steps: [{run: "true"}]}
`
)

// fakeSubmit records fires; IDs seen twice answer store.ErrExists, as a store.
type fakeSubmit struct {
	mu    sync.Mutex
	fires []Fire
	seen  map[string]bool
	err   error
}

func (f *fakeSubmit) Fire(_ context.Context, fr Fire) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	if f.seen == nil {
		f.seen = map[string]bool{}
	}
	if f.seen[fr.ID] {
		return store.ErrExists
	}
	f.seen[fr.ID] = true
	f.fires = append(f.fires, fr)
	return nil
}

func (f *fakeSubmit) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.fires)
}

func registry(t *testing.T, wfs map[string]string) *store.Memory {
	t.Helper()
	m := store.NewMemory()
	for name, src := range wfs {
		if _, err := m.PutWorkflow(bg, store.Workflow{Name: name, Version: name + "-v", Source: []byte(src), Created: time.Unix(1, 0)}); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// Each matching minute fires once, even when checked again or by a new
// Cron (a restarted server); a broken workflow is skipped.
func TestCron(t *testing.T) {
	reg := registry(t, map[string]string{"nightly": hourly, "push": onPush, "broken": "on: [\n"})
	sub := &fakeSubmit{}
	now := at("2026-12-11T10:00:20Z")
	c := &Cron{Registry: reg, Submit: sub, Now: func() time.Time { return now }}
	if err := c.Check(bg); err != nil || sub.count() != 2 {
		t.Fatal(err, sub.fires)
	}
	f := sub.fires[0]
	if f.Workflow != "nightly" || f.Version != "nightly-v" || f.Event != "schedule" || f.Untrusted || f.ID == sub.fires[1].ID {
		t.Fatalf("%+v", sub.fires)
	}
	_ = c.Check(bg)
	restarted := &Cron{Registry: reg, Submit: sub, Now: c.Now}
	if err := restarted.Check(bg); err != nil || sub.count() != 2 {
		t.Fatal("refired:", err, sub.count())
	}
	checkCatchUp(t, c, sub, &now)
}

// checkCatchUp: a later check fires the slots since the last; one far
// behind (or with the clock gone back) fires only now.
func checkCatchUp(t *testing.T, c *Cron, sub *fakeSubmit, now *time.Time) {
	t.Helper()
	*now = at("2026-12-11T10:31:00Z") // 10:01..10:31: the 10:30 slot
	if err := c.Check(bg); err != nil || sub.count() != 3 {
		t.Fatal("catch up:", err, sub.count())
	}
	*now = at("2026-12-11T15:00:00Z") // far behind: only now
	if err := c.Check(bg); err != nil || sub.count() != 5 {
		t.Fatal("skip:", err, sub.count())
	}
	*now = at("2026-12-11T14:00:00Z") // the clock went back
	if err := c.Check(bg); err != nil || sub.count() != 5 {
		t.Fatal("back:", err, sub.count())
	}
}

type failingReg struct{ *store.Memory }

func (failingReg) ListWorkflows(context.Context, string) ([]store.Workflow, error) {
	return nil, errors.New("disk gone")
}

func TestCronErrors(t *testing.T) {
	now := func() time.Time { return at("2026-12-11T10:00:00Z") }
	c := &Cron{Registry: failingReg{store.NewMemory()}, Submit: &fakeSubmit{}, Now: now}
	if err := c.Check(bg); err == nil {
		t.Fatal("list error dropped")
	}
	c = &Cron{Registry: registry(t, map[string]string{"nightly": hourly}), Submit: &fakeSubmit{err: errors.New("full")}, Now: now}
	if err := c.Check(bg); err == nil {
		t.Fatal("submit error dropped")
	}
}

// Run checks at once and then every tick, reporting errors, until stopped.
func TestCronRun(t *testing.T) {
	sub := &fakeSubmit{}
	errs := make(chan error, 10)
	c := &Cron{Registry: failingReg{store.NewMemory()}, Submit: sub, Every: time.Millisecond, Report: func(err error) { errs <- err }}
	ctx, stop := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	<-errs
	<-errs
	stop()
	<-done
	c = &Cron{Registry: store.NewMemory(), Submit: sub}
	ctx, stop = context.WithCancel(bg)
	stop()
	c.Run(ctx)
	if !c.last.IsZero() && c.last.After(time.Now()) {
		t.Fatal(c.last)
	}
}
