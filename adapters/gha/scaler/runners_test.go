package scaler

import (
	"errors"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// hookLog records BeforeRemove calls.
type hookLog struct {
	mu  sync.Mutex
	got []RunnerInfo
}

func (h *hookLog) hook(r RunnerInfo) { h.mu.Lock(); h.got = append(h.got, r); h.mu.Unlock() }

func (h *hookLog) calls() []RunnerInfo {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]RunnerInfo{}, h.got...)
}

// Snapshots carry the backend id; BeforeRemove runs once, before a
// retirement and when a runner's sandbox is found gone.
func TestRunnerInfosAndBeforeRemove(t *testing.T) {
	var hl hookLog
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.BeforeRemove = hl.hook })
	if err := f.sc.Watch(bg); err != nil {
		t.Fatal(err)
	}
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n[0], Job: ci.Job{Owner: "o", Repository: "r"}}}})
	infos := f.sc.RunnerInfos()
	if len(infos) != 2 {
		t.Fatalf("infos %+v", infos)
	}
	for _, i := range infos {
		if i.Container != "gha/gha."+i.Name || i.Busy != (i.Name == n[0]) || i.Image.Ref != "runner:1" {
			t.Errorf("info %+v", i)
		}
	}
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n[0]}}})
	got := hl.calls()
	if len(got) != 1 || got[0].Name != n[0] || got[0].Container != "gha/gha."+n[0] || got[0].Job.Repo != "o/r" {
		t.Fatalf("hook after retire: %+v", got)
	}
	f.exit(n[1])
	waitFor(t, "exit forgotten", func() bool { return len(f.sc.Runners()) == 0 })
	if got := hl.calls(); len(got) != 2 || got[1].Name != n[1] {
		t.Fatalf("hook after exit: %+v", got)
	}
}

// A failed removal calls the hook once (not again on the retry); a runner
// whose id never became known is skipped.
func TestBeforeRemoveOnce(t *testing.T) {
	var hl hookLog
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.BeforeRemove = hl.hook })
	fh := &failingHub{Hub: f.hub}
	sc, err := New(f.opts, f.pool, fh)
	if err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	if err := sc.HandleEvent(bg, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	var name string
	for n := range sc.Runners() {
		name = n
	}
	fh.deleteErr = errors.New("daemon busy")
	_ = sc.HandleEvent(bg, ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: name}}})
	fh.deleteErr = nil
	sc.Tick(bg)
	if got := hl.calls(); len(got) != 1 || len(sc.Runners()) != 0 {
		t.Fatalf("hook calls %+v, runners %v", got, sc.Runners())
	}

	fh.listErr = errors.New("list")
	if err := sc.HandleEvent(bg, ci.Event{Demand: 1}); err != nil {
		t.Fatal(err)
	}
	if infos := sc.RunnerInfos(); len(infos) != 1 || infos[0].Container != "" {
		t.Fatalf("id known despite list errors: %+v", infos)
	}
	for n := range sc.Runners() {
		name = n
	}
	_ = sc.HandleEvent(bg, ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: name}}})
	if got := hl.calls(); len(got) != 1 {
		t.Fatalf("hook for a runner without id: %+v", got)
	}
}

// Adopted runners and Sync learn the ids too.
func TestAdoptLearnsIDs(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	sc := f.newScaler()
	if n, err := sc.Adopt(bg); err != nil || n != 1 {
		t.Fatalf("adopt %d %v", n, err)
	}
	sc.mu.Lock()
	for _, r := range sc.runners {
		if r.container != "gha/gha."+r.name {
			t.Errorf("adopted %s: id %q", r.name, r.container)
		}
		r.container = ""
	}
	sc.mu.Unlock()
	if err := sc.Sync(bg); err != nil {
		t.Fatal(err)
	}
	for _, i := range sc.RunnerInfos() {
		if i.Container == "" {
			t.Errorf("sync didn't learn %s", i.Name)
		}
	}
}
