package scaler

import (
	"strings"
	"testing"
	"time"
)

func TestPhaseDurations(t *testing.T) {
	t0 := time.Unix(1000, 0)
	at := func(s float64) time.Time { return t0.Add(time.Duration(s * float64(time.Second))) }
	// cold start for the job: queued 0, pool 0.5, daemon decides 1.5, ...
	p := Phases{Queued: at(0), PoolAssigned: at(0.5), Decided: at(1.5), Registered: at(1.8), Prepared: at(1.85), Started: at(2.7),
		RunnerAssigned: at(10.0)}
	ParseContainerPhases(strings.NewReader("entrypoint 1003.0\nconfig 1003.2\ndockerd_start 1003.3\ndockerd_ready 1006.3\n"+
		"runner_start 1006.4\njob_hook 1011.0\njob_hook 1099\njob_ready 1011.1\nbogus\nx y\n"), &p)
	p.JobStarted = at(25) // daemon hears late (batched messages): must not matter
	d, total := p.Durations()
	want := map[string]float64{"queue": 0.5, "dispatch": 1.0, "register": 0.3, "prepare": 0.05, "container": 0.85, "boot": 0.3,
		"config": 0.3, "dockerd": 3.0, "runner_start": 0.1, "runner_session": 3.6, "job_fetch": 1.0, "volumes": 0.1}
	for k, v := range want {
		if got := d[k].Seconds(); got < v-0.01 || got > v+0.01 {
			t.Errorf("%s = %.3f, want %.2f", k, got, v)
		}
	}
	if total.Seconds() < 11.09 || total.Seconds() > 11.11 {
		t.Errorf("total = %v, want 11.1s (queued -> first step)", total)
	}
	var sum float64
	for _, v := range want {
		sum += v
	}
	if sum < 11.09 || sum > 11.11 {
		t.Errorf("phases must add up to the total: %.2f", sum)
	}
	if s := p.Summary(); !strings.HasPrefix(s, "queue=0.50s dispatch=1.00s register=0.30s") || !strings.HasSuffix(s, "total=11.10s") {
		t.Errorf("summary: %s", s)
	}
	// warm runner (started before the job came): no cold-start phases
	w := Phases{Queued: at(0), PoolAssigned: at(0.5), Decided: at(-60), Registered: at(-59.7), Prepared: at(-59.7), Started: at(-59),
		RunnerAssigned: at(1.0), JobHook: at(2.0), JobReady: at(2.0)}
	d, total = w.Durations()
	if _, ok := d["dockerd"]; ok || d["runner_session"] != 500*time.Millisecond || total != 2*time.Second {
		t.Errorf("warm: %v total %v", d, total)
	}
}

func TestGitHubQueuePhases(t *testing.T) {
	t0 := time.Unix(2000, 0)
	p := Phases{Queued: t0, PoolAssigned: t0.Add(1500 * time.Millisecond), Decided: t0.Add(2 * time.Second)}
	d, _ := p.Durations()
	if d["queue"] != 1500*time.Millisecond || d["dispatch"] != 500*time.Millisecond {
		t.Fatalf("github phases: %v", d)
	}
}

// GitHub leaves queueTime empty: the wait is measured from the scale set handoff.
func TestTotalFromPoolHandoffWithoutQueueTime(t *testing.T) {
	t0 := time.Unix(3000, 0)
	p := Phases{PoolAssigned: t0, Decided: t0.Add(100 * time.Millisecond), Registered: t0.Add(500 * time.Millisecond),
		Prepared: t0.Add(500 * time.Millisecond), Started: t0.Add(3 * time.Second), RunnerAssigned: t0.Add(12 * time.Second),
		JobHook: t0.Add(15 * time.Second), JobReady: t0.Add(15 * time.Second)}
	_, total := p.Durations()
	if total != 15*time.Second {
		t.Fatalf("total = %v, want 15s from the scale set handoff", total)
	}
}
