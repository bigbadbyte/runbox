package scaler

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// phases sets runner name's phases file in the fake backend.
func (f *fixture) phases(name, body string) {
	f.t.Helper()
	sb := f.store.Sandbox("gha/gha." + name)
	if sb == nil {
		f.t.Fatalf("no sandbox %s", name)
	}
	sb.SetFile(PhasesFile, []byte(body))
}

// A runner that never reports runner_start is replaced after the start
// timeout; one that booted, or took a job, stays. Adopted runners count
// as booted.
func TestStartTimeout(t *testing.T) {
	r := &rec{counts: map[string]int{}}
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.StartTimeout, o.MaxRunners, o.MinRunners, o.Recorder = 5*time.Minute, 3, 3, r
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 0})
	n := f.names()
	f.phases(n[0], "entrypoint 1\nrunner_start 2.5\n")
	f.phases(n[1], "entrypoint 1\nrunner_start nope\nrunner_start 0\n")
	f.event(ci.Event{Demand: 0, Started: []ci.RunnerJob{{Runner: n[2]}}})
	f.clock.Add(4 * time.Minute)
	f.sc.Tick(bg)
	if len(f.names()) != 3 {
		t.Fatalf("early: %v", f.names())
	}
	f.clock.Add(2 * time.Minute)
	f.sc.Tick(bg)
	got := f.names()
	if len(got) != 3 || !slices.Contains(got, n[0]) || slices.Contains(got, n[1]) || !slices.Contains(got, n[2]) {
		t.Fatalf("after timeout: %v (was %v)", got, n)
	}
	if r.get("removed:"+ReasonStartTimeout) != 1 {
		t.Fatalf("reason counts %v", r.counts)
	}
	f.hub.Close()
	f.startHub(f.hubConfig())
	f.sc = f.newScaler()
	if _, err := f.sc.Adopt(bg); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(time.Hour)
	f.sc.Tick(bg)
	if len(f.names()) != 3 {
		t.Fatalf("adopted runners timed out: %v", f.names())
	}
}

// noFiles is a Sandboxes that can't read files.
type noFiles struct{ Sandboxes }

// The start timeout needs a file reader; off, none is needed.
func TestStartTimeoutNeedsReader(t *testing.T) {
	f := newFixture(t, nil)
	o := f.opts
	o.StartTimeout = time.Minute
	if _, err := New(o, f.pool, noFiles{f.hub}); err == nil || !strings.Contains(err.Error(), "read files") {
		t.Fatalf("want error, got %v", err)
	}
	o.StartTimeout = 0
	sc, err := New(o, f.pool, noFiles{f.hub})
	if err != nil {
		t.Fatal(err)
	}
	sc.checkBooted(context.Background())
}
