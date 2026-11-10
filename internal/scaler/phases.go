package scaler

import (
	"bufio"
	"io"
	"strconv"
	"strings"
	"time"
)

// Prep phases: from "a job is queued" to "the job's first step can run",
// sequential and non-overlapping along the critical path. GitHub's
// timestamps are its clock; daemon and container share the host clock.
//
//	queue          GitHub: job queued -> handed to this scale set (GitHub
//	               currently leaves queueTime empty in scale set messages,
//	               so this is usually absent)
//	dispatch       GitHub -> daemon: scale set got the job -> daemon starts a
//	               runner for it (message delivery; includes waiting for a
//	               free slot when maxRunners is reached)
//	admission      gha-scaleset: waiting for room for the runner's min
//	               (rfc GHA-011; absent when there was room right away)
//	register       gha-scaleset: JIT registration at GitHub (API call)
//	prepare        gha-scaleset: volume slots, disk image, registry cache token
//	container      gha-scaleset: docker create + start (Sysbox)
//	boot           runner image: container start -> entrypoint running
//	config         runner image: iptables backend, daemon.json, registry config
//	dockerd        runner image: private dockerd start -> ready
//	runner_start   runner image: dockerd ready -> runner process launched
//	runner_session runner + GitHub: runner process start -> GitHub assigned
//	               it the job (listener login, session, assignment)
//	job_fetch      runner + GitHub: assigned -> job downloaded, hook runs
//	volumes        job-started hook: waiting for per-job volumes
//
// Exported as gha_scaleset_runner_prep_phase_seconds{phase}; the job's wait
// (queued, or else handed to the scale set -> first step) as
// gha_scaleset_runner_prep_seconds. register+prepare+container is
// gha-scaleset's own work; dispatch is GitHub's message latency plus any
// slot wait. A runner that was already up when the job came (minRunners)
// has no register..dockerd phases on the critical path; those are skipped.
var PrepPhases = []string{"queue", "dispatch", "admission", "register", "prepare", "container", "boot", "config", "dockerd", "runner_start", "runner_session", "job_fetch", "volumes"}

// Phases is one runner's prep timeline (all times absolute).
type Phases struct {
	Decided time.Time // scaler decided to start this runner
	// WaitedFrom: the profile started waiting for room for its min (rfc
	// GHA-011); zero = got room right away. admission = WaitedFrom -> Decided.
	WaitedFrom                    time.Time
	Registered, Prepared, Started time.Time
	// From the container (zero if the image doesn't write them).
	Entrypoint, Config, DockerdStart, DockerdReady, RunnerStart, JobHook, JobReady time.Time
	JobStarted                                                                     time.Time // CI system reported the job as started (daemon clock)
	// CI system's own timestamps (its clock): queued, handed to the pool,
	// assigned to this runner.
	Queued, PoolAssigned, RunnerAssigned time.Time
}

// ParseContainerPhases reads "<phase> <unix seconds>" lines.
func ParseContainerPhases(r io.Reader, p *Phases) {
	sc := bufio.NewScanner(r)
	for sc.Scan() {
		f := strings.Fields(sc.Text())
		if len(f) != 2 {
			continue
		}
		sec, err := strconv.ParseFloat(f[1], 64)
		if err != nil || sec <= 0 {
			continue
		}
		t := time.Unix(0, int64(sec*1e9))
		switch f[0] {
		case "entrypoint":
			p.Entrypoint = t
		case "config":
			p.Config = t
		case "dockerd_start":
			p.DockerdStart = t
		case "dockerd_ready":
			p.DockerdReady = t
		case "runner_start":
			p.RunnerStart = t
		case "job_hook":
			if p.JobHook.IsZero() {
				p.JobHook = t
			}
		case "job_ready":
			if p.JobReady.IsZero() {
				p.JobReady = t
			}
		}
	}
}

// Durations returns the phases that can be computed (missing or
// out-of-order ends skipped) and the total wait: queued -> first step.
func (p Phases) Durations() (map[string]time.Duration, time.Duration) {
	out := map[string]time.Duration{}
	add := func(name string, a, b time.Time) {
		if !a.IsZero() && !b.IsZero() && !b.Before(a) {
			out[name] = b.Sub(a)
		}
	}
	jobArrived := p.JobHook // first in-container sign of the job
	if jobArrived.IsZero() {
		jobArrived = p.JobStarted
	}
	add("queue", p.Queued, p.PoolAssigned)
	warm := !p.PoolAssigned.IsZero() && !p.Started.IsZero() && p.Started.Before(p.PoolAssigned)
	if !warm {
		if !p.WaitedFrom.IsZero() && !p.WaitedFrom.Before(p.PoolAssigned) {
			add("dispatch", p.PoolAssigned, p.WaitedFrom)
			add("admission", p.WaitedFrom, p.Decided)
		} else {
			add("dispatch", p.PoolAssigned, p.Decided)
		}
		add("register", p.Decided, p.Registered)
		add("prepare", p.Registered, p.Prepared)
		add("container", p.Prepared, p.Started)
		add("boot", p.Started, p.Entrypoint)
		add("config", p.Entrypoint, p.DockerdStart)
		add("dockerd", p.DockerdStart, p.DockerdReady)
		add("runner_start", p.DockerdReady, p.RunnerStart)
		add("runner_session", p.RunnerStart, p.RunnerAssigned)
	} else {
		add("runner_session", p.PoolAssigned, p.RunnerAssigned)
	}
	add("job_fetch", p.RunnerAssigned, jobArrived)
	add("volumes", p.JobHook, p.JobReady)
	end := p.JobReady
	if end.IsZero() {
		end = jobArrived
	}
	start := p.Queued
	if start.IsZero() {
		start = p.PoolAssigned
	}
	if start.IsZero() {
		start = p.Decided
	}
	var total time.Duration
	if !start.IsZero() && !end.IsZero() && end.After(start) {
		total = end.Sub(start)
	}
	return out, total
}

// Summary renders the phases in order for a log line ("register=0.21s ...").
func (p Phases) Summary() string {
	d, total := p.Durations()
	var parts []string
	for _, n := range PrepPhases {
		if v, ok := d[n]; ok {
			parts = append(parts, n+"="+strconv.FormatFloat(v.Seconds(), 'f', 2, 64)+"s")
		}
	}
	return strings.Join(parts, " ") + " total=" + strconv.FormatFloat(total.Seconds(), 'f', 2, 64) + "s"
}
