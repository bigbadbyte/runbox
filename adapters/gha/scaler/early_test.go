package scaler

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// volRec is a rec that also records volume attaches.
type volRec struct{ rec }

func (r *volRec) VolumeAttach(kind string, ok bool) {
	r.inc("vol:" + kind + ":" + strconv.FormatBool(ok))
}
func (r *volRec) VolumeAttachTime(kind, phase string, _ time.Duration) {
	r.inc("voltime:" + kind + ":" + phase)
}
func (r *volRec) EarlyAttach(result string) { r.inc("early:" + result) }

var _ VolumeRecorder = (*volRec)(nil)

func earlyFixture(t *testing.T) (*fixture, *recManager, *volRec) {
	t.Helper()
	m, r := &recManager{}, &volRec{}
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.JobVolumes = JobVolumes{M: m, Kinds: []string{"repo", "workflow"}}
		o.Recorder = r
	})
	f.sc.SetOnline(true)
	return f, m, r
}

func runJob(id, run, wf string) ci.Job {
	return ci.Job{ID: id, Owner: "acme", Repository: "app", RunID: run, WorkflowRef: "acme/app/.github/workflows/" + wf + ".yml@refs/heads/main"}
}

func claim(run string) string { return "boot 1\njob_claim 1764331200.5 Acme/App " + run + "\n" }

// attaches returns the attach calls of runner name.
func attaches(m *recManager, name string) []string {
	var out []string
	for _, c := range m.got() {
		if strings.HasPrefix(c, "attach "+name+" ") {
			out = append(out, strings.Fields(c)[2]+" "+strings.Fields(c)[3])
		}
	}
	return out
}

func TestParseClaim(t *testing.T) {
	for in, want := range map[string]string{
		"job_claim 12.5 acme/app 7":               "acme app 7",
		"x\n  job_claim 3 a-b/c.d 99  \n":         "a-b c.d 99",
		"job_claim 0 acme/app 7":                  "",
		"job_claim 1 acme/.. 7":                   "",
		"job_claim 1 acme/. 7":                    "",
		"job_claim 1 .acme/app 7":                 "",
		"job_claim 1 acme/app x":                  "",
		"job_claim 1 acme/app/x 7":                "",
		"job_claim 1 acme/app 7 extra":            "",
		"job_claim 1 acme/. 7\njob_claim 2 o/r 3": "o r 3",
	} {
		c, ok := parseClaim(in)
		got := ""
		if ok {
			got = c.Owner + " " + c.Repository + " " + c.RunID
		}
		if got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	if c, _ := parseClaim("job_claim 12.5 a/b 1"); !c.At.Equal(time.Unix(12, 5e8)) {
		t.Fatalf("at %v", c.At)
	}
}

// A claim matching an offer attaches both kinds with the OFFER's identity
// before the start message; the start message confirms and attaches nothing
// more. The claim is read once.
func TestEarlyAttachConfirmed(t *testing.T) {
	f, m, r := earlyFixture(t)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	f.sc.checkClaims(bg)
	f.sc.WaitAttach()
	if got := attaches(m, n); !slices.Equal(got, []string{"repo acme/app", "workflow acme/app/ci"}) {
		t.Fatalf("early: %q", got)
	}
	f.sc.checkClaims(bg) // seen: not read again
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n, Job: runJob("j1", "7", "ci")}}})
	f.sc.WaitAttach()
	if got := attaches(m, n); len(got) != 2 {
		t.Fatalf("attached again: %q", got)
	}
	for _, k := range []string{"early:attached", "early:confirmed", "vol:repo:true", "voltime:repo:claimed", "voltime:workflow:mount", "voltime:repo:scheduled"} {
		if r.get(k) != 1 {
			t.Errorf("%s = %d (%v)", k, r.get(k), r.counts)
		}
	}
	f.clock.Add(time.Hour)
	f.sc.Tick(bg)
	if !slices.Contains(f.names(), n) {
		t.Fatal("confirmed runner expired")
	}
}

// Two open jobs of the run with different workflows: only the repo volume
// goes early; the start message attaches the workflow volume.
func TestEarlyAttachRepoOnly(t *testing.T) {
	f, m, _ := earlyFixture(t)
	f.event(ci.Event{Demand: 2, Assigned: []ci.Offer{{Job: runJob("a", "7", "ci")}, {Job: runJob("b", "7", "lint")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	f.sc.checkClaims(bg)
	f.sc.WaitAttach()
	if got := attaches(m, n); !slices.Equal(got, []string{"repo acme/app"}) {
		t.Fatalf("early: %q", got)
	}
	f.event(ci.Event{Demand: 2, Started: []ci.RunnerJob{{Runner: n, Job: runJob("b", "7", "lint")}}})
	f.sc.WaitAttach()
	if got := attaches(m, n); !slices.Equal(got, []string{"repo acme/app", "workflow acme/app/lint"}) {
		t.Fatalf("after start: %q", got)
	}
}

// A start message naming another repo (or workflow) kills the runner.
func TestEarlyAttachMismatch(t *testing.T) {
	f, _, r := earlyFixture(t)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	f.sc.checkClaims(bg)
	other := runJob("j1", "7", "other")
	f.event(ci.Event{Demand: 0, Started: []ci.RunnerJob{{Runner: n, Job: other}}})
	f.sc.WaitAttach()
	if slices.Contains(f.names(), n) || r.get("early:mismatch") != 1 || r.get("removed:"+ReasonOther) != 1 {
		t.Fatalf("runner kept: %v %v", f.names(), r.counts)
	}
}

// No start message within the deadline kills the runner.
func TestEarlyAttachExpired(t *testing.T) {
	f, _, r := earlyFixture(t)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	f.sc.checkClaims(bg)
	f.sc.WaitAttach()
	f.clock.Add(claimDeadline)
	f.sc.Tick(bg)
	if !slices.Contains(f.names(), n) {
		t.Fatal("killed at the deadline")
	}
	f.clock.Add(time.Second)
	f.sc.Tick(bg)
	if slices.Contains(f.names(), n) || r.get("early:expired") != 1 {
		t.Fatalf("not expired: %v %v", f.names(), r.counts)
	}
}

// A claim matching no offer is counted once and waits for the start
// message, which then attaches everything. Unparsable or unreadable
// phases files are retried.
func TestEarlyAttachNoOffer(t *testing.T) {
	f, m, r := earlyFixture(t)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.sc.checkClaims(bg) // no phases file yet
	f.phases(n, "boot 1\n")
	f.sc.checkClaims(bg)
	f.phases(n, claim("8"))
	f.sc.checkClaims(bg)
	f.sc.checkClaims(bg)
	if r.get("early:no_offer") != 1 || len(attaches(m, n)) != 0 {
		t.Fatalf("%v %q", r.counts, m.got())
	}
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n, Job: runJob("j1", "7", "ci")}}})
	f.sc.WaitAttach()
	if got := attaches(m, n); len(got) != 2 {
		t.Fatalf("after start: %q", got)
	}
}

// Offers expire after offerTTL; a started job removes its offer; offers
// without an identity are not booked.
func TestOfferBook(t *testing.T) {
	var b offerBook
	t0 := time.Unix(1000, 0)
	b.add(t0, ci.Offer{Job: runJob("a", "7", "ci")}, ci.Offer{Job: ci.Job{Owner: "acme"}}, ci.Offer{Job: runJob("b", "8", "ci")})
	if b.open(t0) != 2 {
		t.Fatalf("booked %d", len(b.offers))
	}
	b.started(runJob("x", "8", "ci")) // other job id of the run: kept
	b.started(runJob("b", "8", "ci"))
	if b.open(t0) != 1 {
		t.Fatal("started offer kept")
	}
	if _, _, ok := b.take(t0.Add(offerTTL), jobClaim{Owner: "acme", Repository: "app", RunID: "7"}); ok {
		t.Fatal("expired offer taken")
	}
	b.add(t0, ci.Offer{Job: ci.Job{Owner: "acme", Repository: "app", RunID: "9", WorkflowRef: "bad"}})
	if _, one, ok := b.take(t0, jobClaim{Owner: "ACME", Repository: "app", RunID: "9"}); !ok || one {
		t.Fatalf("bad workflow: ok %v one %v", ok, one)
	}
}

// The start message (or removal) racing a claim read wins.
func TestEarlyClaimRace(t *testing.T) {
	f, m, _ := earlyFixture(t)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	f.sc.mu.Lock()
	r := f.sc.runners[n]
	r.busy = true
	f.sc.mu.Unlock()
	f.sc.checkClaim(bg, r)
	f.sc.WaitAttach()
	if len(attaches(m, n)) != 0 {
		t.Fatalf("attached on a busy runner: %q", m.got())
	}
}

// WatchClaims returns at once without a repo volume or a file reader, and
// otherwise polls until its context ends.
func TestWatchClaims(t *testing.T) {
	off := newFixture(t, nil)
	off.sc.WatchClaims(bg)
	f, m, _ := earlyFixture(t)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { defer close(done); f.sc.WatchClaims(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	// No WaitAttach while WatchClaims runs: it may still Add to the wait
	// group (production waits for WatchClaims to end first, as here).
	for len(attaches(m, n)) < 2 && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	cancel()
	<-done
	f.sc.WaitAttach()
	if len(attaches(m, n)) != 2 {
		t.Fatalf("not attached: %q", m.got())
	}
}

// Without a VolumeRecorder the attach metrics are dropped quietly.
func TestEarlyNoVolumeRecorder(t *testing.T) {
	m := &recManager{}
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.JobVolumes = JobVolumes{M: m, Kinds: []string{"repo"}}
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1, Available: []ci.Offer{{Ref: "1", Job: runJob("j1", "7", "ci")}}})
	n := f.names()[0]
	f.phases(n, claim("7"))
	f.sc.checkClaims(bg)
	f.sc.WaitAttach()
	if got := attaches(m, n); !slices.Equal(got, []string{"repo acme/app"}) || sandboxtest.FakePid == 0 {
		t.Fatalf("%q", got)
	}
}
