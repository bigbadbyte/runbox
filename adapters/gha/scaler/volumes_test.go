package scaler

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// recVolume is a RunnerVolume (refreshable, gated, listable) that records
// calls.
type recVolume struct {
	name    string
	mu      sync.Mutex
	calls   []string
	fail    map[string]error
	closed  string // gate reason ("" = open)
	runners []string
	jobs    []JobInfo
}

func (v *recVolume) log(s string) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls = append(v.calls, s)
	op, _, _ := strings.Cut(s, " ")
	return v.fail[op]
}

func (v *recVolume) got() []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.calls)
}

func (v *recVolume) Name() string               { return v.name }
func (v *recVolume) Prepare(r string) error     { return v.log("prepare " + r) }
func (v *recVolume) Release(r string) error     { return v.log("release " + r) }
func (v *recVolume) Runners() ([]string, error) { return v.runners, v.log("runners") }
func (v *recVolume) Open() (bool, string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.closed == "", v.closed
}
func (v *recVolume) Finished(_ context.Context, r string, j JobInfo) {
	v.mu.Lock()
	v.jobs = append(v.jobs, j)
	v.mu.Unlock()
	_ = v.log("finished " + r + " " + j.Result)
}

// onlyVolume is a RunnerVolume without the optional interfaces.
type onlyVolume struct{ v *recVolume }

func (o onlyVolume) Name() string           { return o.v.name }
func (o onlyVolume) Prepare(r string) error { return o.v.Prepare(r) }
func (o onlyVolume) Release(r string) error { return o.v.Release(r) }

// gone waits until the scaler noticed runner n's exit.
func (f *fixture) gone(n string) {
	f.t.Helper()
	waitFor(f.t, "runner gone", func() bool { _, ok := f.sc.Runners()[n]; return !ok })
}

func rvFixture(t *testing.T, vs ...RunnerVolume) *fixture {
	t.Helper()
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Volumes = vs })
	if err := f.sc.Watch(bg); err != nil {
		t.Fatal(err)
	}
	f.sc.SetOnline(true)
	return f
}

// Prepared before the sandbox; a finished job is offered with its result,
// then released; a plain volume is released at once.
func TestVolumeLifecycle(t *testing.T) {
	v, p := &recVolume{name: "data"}, &recVolume{name: "plain"}
	f := rvFixture(t, v, onlyVolume{p})
	f.event(ci.Event{Demand: 1})
	n := f.names()
	if len(n) != 1 || !slices.Equal(v.got(), []string{"prepare " + n[0]}) || !slices.Equal(p.got(), []string{"prepare " + n[0]}) {
		t.Fatalf("%v %q %q", n, v.got(), p.got())
	}
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n[0], Job: ghJob}}})
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n[0], Result: "success", Job: ghJob}}})
	f.sc.WaitAttach()
	want := []string{"prepare " + n[0], "finished " + n[0] + " success", "release " + n[0]}
	if !slices.Equal(v.got(), want) {
		t.Fatalf("refreshable: %q", v.got())
	}
	if !slices.Equal(p.got(), []string{"prepare " + n[0], "release " + n[0]}) {
		t.Fatalf("plain: %q", p.got())
	}
	if v.jobs[0].Repo != "acme/app" || v.jobs[0].Workflow != "ci.yml" {
		t.Fatalf("job = %+v", v.jobs[0])
	}
}

// A runner that never ran a job is released without an offer.
func TestVolumeIdleRunnerNotOffered(t *testing.T) {
	v := &recVolume{name: "data"}
	f := rvFixture(t, v)
	f.event(ci.Event{Demand: 1})
	n := f.names()[0]
	f.event(ci.Event{Demand: 0})
	f.exit(n)
	f.gone(n)
	f.sc.WaitAttach()
	if got := v.got(); !slices.Equal(got, []string{"prepare " + n, "release " + n}) {
		t.Fatalf("%q", got)
	}
}

// The sandbox is gone before GitHub reports the result: the offer waits
// for it (late result), or gives up after ResultWait or at Shutdown.
func TestVolumeAwaitsResult(t *testing.T) {
	old := ResultWait
	defer func() { ResultWait = old }()
	ResultWait = time.Hour
	v := &recVolume{name: "data"}
	f := rvFixture(t, v)
	f.event(ci.Event{Demand: 1})
	n := f.names()[0]
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n, Job: ghJob}}})
	f.exit(n)
	f.gone(n)
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n, Result: "failure"}}})
	f.sc.WaitAttach()
	if got := v.got(); !slices.Equal(got, []string{"prepare " + n, "finished " + n + " failure", "release " + n}) {
		t.Fatalf("late result: %q", got)
	}

	ResultWait = time.Millisecond
	f.event(ci.Event{Demand: 1})
	n2 := f.names()[0]
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n2, Job: ghJob}}})
	f.exit(n2)
	f.gone(n2)
	f.sc.WaitAttach()
	if got := v.got(); got[len(got)-1] != "release "+n2 || slices.Contains(got, "finished "+n2+" ") {
		t.Fatalf("timeout: %q", got)
	}

	ResultWait = time.Hour
	f.event(ci.Event{Demand: 1})
	n3 := f.names()[0]
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n3, Job: ghJob}}})
	f.exit(n3)
	f.gone(n3)
	f.sc.Shutdown(bg, false)
	f.sc.WaitAttach()
	if got := v.got(); got[len(got)-1] != "release "+n3 {
		t.Fatalf("shutdown: %q", got)
	}
	f.sc.resultLocked("gha-acme-00000000", "success") // nobody waits: no-op
}

// A failed prepare releases the volumes prepared so far and revokes; a
// failed create releases them all.
func TestVolumeStartFailures(t *testing.T) {
	a, b := &recVolume{name: "a"}, &recVolume{name: "b", fail: map[string]error{"prepare": errors.New("no space")}}
	f := rvFixture(t, a, b)
	f.event(ci.Event{Demand: 1})
	if len(f.names()) != 0 || len(f.pool.revokes()) != 1 {
		t.Fatalf("%v %v", f.names(), f.pool.revokes())
	}
	ga := a.got()
	if len(ga) != 2 || !strings.HasPrefix(ga[1], "release ") {
		t.Fatalf("a: %q", ga)
	}
	b.fail = map[string]error{"release": errors.New("busy")} // logged only
	f.backend.CreateErr = errors.New("no runtime")
	f.event(ci.Event{Demand: 1})
	gb := b.got()
	if !strings.HasPrefix(gb[len(gb)-1], "release ") {
		t.Fatalf("b after failed create: %q", gb)
	}
}

// A closed gate holds new runners back and is logged once per change.
func TestVolumeGate(t *testing.T) {
	v := &recVolume{name: "data", closed: "space"}
	f := rvFixture(t, v)
	f.event(ci.Event{Demand: 2})
	if len(f.names()) != 0 || f.sc.QueueReason() != "space" {
		t.Fatalf("%v %q", f.names(), f.sc.QueueReason())
	}
	v.mu.Lock()
	v.closed = ""
	v.mu.Unlock()
	f.sc.Tick(bg)
	if len(f.names()) != 2 || f.sc.QueueReason() != "" {
		t.Fatalf("%v %q", f.names(), f.sc.QueueReason())
	}
}

// Stale clones with this prefix and no runner go; others stay.
func TestCleanupStaleVolumes(t *testing.T) {
	v := &recVolume{name: "data"}
	f := rvFixture(t, v, onlyVolume{&recVolume{name: "plain"}})
	f.event(ci.Event{Demand: 1})
	live := f.names()[0]
	v.runners = []string{live, "gha-acme-deadbeef", "gha-acme-cafecafe", "other-12345678"}
	v.fail = map[string]error{}
	f.sc.CleanupStaleSlots()
	got := v.got()
	if !slices.Contains(got, "release gha-acme-deadbeef") || slices.Contains(got, "release "+live) || slices.Contains(got, "release other-12345678") {
		t.Fatalf("%q", got)
	}
	v.fail = map[string]error{"release": errors.New("busy")}
	f.sc.CleanupStaleSlots()
	v.fail = map[string]error{"runners": errors.New("io")}
	before := len(v.got())
	f.sc.CleanupStaleSlots()
	if len(v.got()) != before+1 {
		t.Fatal("released after a failed listing")
	}
}
