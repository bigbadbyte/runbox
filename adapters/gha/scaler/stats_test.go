package scaler

import (
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

// The recorder sees starts, jobs (with their run time) and removals by
// reason; Stats counts idle, busy and pending runners.
func TestRecorderAndStats(t *testing.T) {
	r := &rec{}
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Recorder = r; o.MinRunners = 1 })
	fh := &failingHub{Hub: f.hub}
	sc, err := New(f.opts, f.pool, fh)
	if err != nil {
		t.Fatal(err)
	}
	if err := sc.Watch(bg); err != nil {
		t.Fatal(err)
	}
	sc.SetOnline(true)
	_ = sc.HandleEvent(bg, ci.Event{Demand: 2})
	var n []string
	for name := range sc.Runners() {
		n = append(n, name)
	}
	slices.Sort(n)
	_ = sc.HandleEvent(bg, ci.Event{Demand: 2, Started: []ci.RunnerJob{{Runner: n[0]}}})
	if st := sc.Stats(); len(st.Images) != 3 || st.Images[0] != (RunnerImage{Ref: "runner:1"}) {
		t.Fatalf("images %+v", st.Images)
	} else if st.Images = nil; !reflect.DeepEqual(st, Stats{Desired: 3, Idle: 2, Busy: 1, Min: 1, Max: 3, Online: true}) {
		t.Fatalf("stats %+v", st)
	}
	f.clock.Add(time.Minute)
	_ = sc.HandleEvent(bg, ci.Event{Demand: -1, Completed: []ci.RunnerJob{{Runner: n[0], Result: "success"}, {Runner: "unknown"}}})
	fh.deleteErr = errors.New("busy daemon")
	_ = sc.HandleEvent(bg, ci.Event{Demand: -1, Completed: []ci.RunnerJob{{Runner: n[1]}}})
	if st := sc.Stats(); st.Pending != 1 {
		t.Fatalf("pending %+v", st)
	}
	fh.deleteErr = nil
	f.exit(n[2])
	waitFor(t, "exit recorded", func() bool { return r.get("removed:exited") == 1 })
	if r.get("started") < 3 || r.get("jobStarted") != 1 || r.get("job:success") != 1 || r.get("removed:job_completed") != 1 ||
		r.get("removeFailed") < 1 || r.durs[0] != time.Minute {
		t.Fatalf("counts %v durs %v", r.counts, r.durs)
	}
	f.pool.registerErr = errors.New("down")
	sc.Tick(bg)
	if r.get("startFailed") == 0 {
		t.Fatal("start failure not recorded")
	}
}
