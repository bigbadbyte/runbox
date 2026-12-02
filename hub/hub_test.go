package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

var bg = context.Background()

func TestCreateExecDelete(t *testing.T) {
	f := newFixture(t, nil)
	h, res, err := f.hub.Create(bg, "wisp", execJob("t1"))
	if err != nil {
		t.Fatal(err)
	}
	if h != "exec.t1" || res.Backend != "strong" {
		t.Fatalf("handle %q backend %q (want the first backend meeting hardened)", h, res.Backend)
	}
	if err := f.run("wisp", h); err != nil {
		t.Fatal(err)
	}
	infos, _ := f.hub.List(bg, "wisp")
	if len(infos) != 1 || infos[0].ID != "wisp/exec.t1" || infos[0].State != StateRunning {
		t.Fatalf("list: %+v", infos)
	}
	if err := f.hub.Delete(bg, "wisp", h); err != nil {
		t.Fatal(err)
	}
	if got := f.handles("wisp"); len(got) != 0 {
		t.Fatalf("after delete: %v", got)
	}
	if err := f.hub.Delete(bg, "wisp", h); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("second delete: %v", err)
	}
}

// List may run while a sandbox starts (the GHA adapter's DNS link polls
// it); go test -race catches unlocked writes to the entry.
func TestListDuringCreate(t *testing.T) {
	f := newFixture(t, nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 200 {
			_, _ = f.hub.List(bg, "wisp")
		}
	}()
	for i := range 5 {
		if _, _, err := f.hub.Create(bg, "wisp", execJob(fmt.Sprintf("l%d", i))); err != nil {
			t.Fatal(err)
		}
	}
	<-done
}

func TestCreateRandomNameAndDuplicate(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("wisp", execJob(""))
	if !strings.HasPrefix(string(h), "exec.") || len(h) != len("exec.")+12 {
		t.Fatalf("generated handle %q", h)
	}
	f.create("wisp", execJob("x"))
	if _, _, err := f.hub.Create(bg, "wisp", execJob("x")); !errors.Is(err, ErrExists) {
		t.Fatalf("duplicate: %v", err)
	}
}

func TestCreateErrors(t *testing.T) {
	f := newFixture(t, nil)
	if _, _, err := f.hub.Create(bg, "nobody", execJob("a")); !errors.Is(err, ErrUnknownClient) {
		t.Fatalf("unknown client: %v", err)
	}
	if _, _, err := f.hub.Create(bg, "ci", execJob("a")); !errors.Is(err, ErrProfileDenied) {
		t.Fatalf("profile not granted: %v", err)
	}
	j := execJob("a")
	j.Profile = "nope"
	if _, _, err := f.hub.Create(bg, "wisp", j); !errors.Is(err, ErrProfileDenied) {
		t.Fatalf("unknown profile: %v", err)
	}
	j = execJob("a")
	j.Start.Resources = &Resources{CPUs: 99}
	if _, _, err := f.hub.Create(bg, "wisp", j); !errors.Is(err, ErrInvalidJob) {
		t.Fatalf("out of bounds: %v", err)
	}
}

// Selection never downgrades: with "strong" unavailable, the exec profile
// (hardened) fails rather than using "weak".
func TestCreateIsolationUnavailable(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		b, _ := c.Registry.Get("strong")
		b.(*sandboxtest.Backend).PreflightErr = errors.New("no runc")
	})
	_, _, err := f.hub.Create(bg, "wisp", execJob("a"))
	if !errors.Is(err, sandbox.ErrIsolationUnavailable) {
		t.Fatalf("want isolation_unavailable, got %v", err)
	}
	if f.hub.adm.(*Ledger).Used() != (Capacity{}) || len(f.handles("wisp")) != 0 {
		t.Fatal("failed create left a booking or entry")
	}
}

func TestCreateBackendAndPrepareFailuresRelease(t *testing.T) {
	boom := errors.New("boom")
	f := newFixture(t, func(c *Config) {
		b, _ := c.Registry.Get("weak")
		b.(*sandboxtest.Backend).CreateErr = boom
		p := c.Profiles["exec"]
		p.Prepare = func(_ context.Context, r Resolved, s *sandbox.Spec) error {
			if r.Name == "bad" {
				return boom
			}
			s.Labels = map[string]string{"prepared": "yes"}
			return nil
		}
		c.Profiles["exec"] = p
	})
	if _, _, err := f.hub.Create(bg, "wisp", agentJob("a")); !errors.Is(err, boom) {
		t.Fatalf("backend create: %v", err)
	}
	if _, _, err := f.hub.Create(bg, "wisp", execJob("bad")); !errors.Is(err, boom) || !strings.Contains(err.Error(), "prepare") {
		t.Fatalf("prepare: %v", err)
	}
	f.create("wisp", execJob("good"))
	if got := f.handles("wisp"); !slices.Equal(got, []string{"exec.good"}) {
		t.Fatalf("handles: %v", got)
	}
	strong, _ := f.cfg.Registry.Get("strong")
	infos, _ := strong.List(bg, "wisp")
	if len(infos) != 1 || infos[0].Labels["prepared"] != "yes" {
		t.Fatalf("prepare hook not applied: %+v", infos)
	}
}

// A client only sees and touches its own sandboxes, even with the right handle.
func TestForeignClientRefused(t *testing.T) {
	f := newFixture(t, nil)
	h := f.create("ci", agentJob("a"))
	if err := f.hub.Delete(bg, "wisp", h); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("foreign delete: %v", err)
	}
	if err := f.hub.UpdateLive(bg, "wisp", h, Job{}); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("foreign update: %v", err)
	}
	if _, err := f.hub.Exec(bg, "wisp", h, sandbox.ProcessSpec{Args: []string{"true"}}); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("foreign exec: %v", err)
	}
	if got := f.handles("wisp"); len(got) != 0 {
		t.Fatalf("wisp sees %v", got)
	}
	if got := f.handles("ci"); !slices.Equal(got, []string{string(h)}) {
		t.Fatalf("ci sees %v", got)
	}
	// The backend sandbox carries the client's configured owner.
	weak, _ := f.cfg.Registry.Get("weak")
	if own, _ := weak.List(bg, "ci"); len(own) != 1 {
		t.Fatalf("owner ci: %+v", own)
	}
	if _, err := f.hub.List(bg, "nobody"); !errors.Is(err, ErrUnknownClient) {
		t.Fatalf("unknown client list: %v", err)
	}
}

func TestAdmissionRefusalHasReasonAndRetryAfter(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.Admission = &Ledger{CPUs: 1.5, MemoryMB: 4096, RetryAfter: 7 * time.Second} })
	f.create("wisp", execJob("a"))
	_, _, err := f.hub.Create(bg, "wisp", execJob("b"))
	var ref *Refusal
	if !errors.As(err, &ref) || !errors.Is(err, ErrAdmission) {
		t.Fatalf("want *Refusal, got %v", err)
	}
	if !strings.Contains(ref.Reason, "cpu: need 1, free 0.5 of 1.5") || ref.RetryAfter != 7*time.Second || !slices.Equal(ref.Causes, []string{"cpus"}) {
		t.Fatalf("refusal: %+v", ref)
	}
	if got := f.handles("wisp"); len(got) != 1 {
		t.Fatalf("refused create left an entry: %v", got)
	}
	if err := f.hub.Delete(bg, "wisp", "exec.a"); err != nil {
		t.Fatal(err)
	}
	f.create("wisp", execJob("b")) // the booking was released
}

func TestLedgerMemoryAndDefaults(t *testing.T) {
	l := &Ledger{MemoryMB: 100}
	if r := l.Admit(Request{Key: "a", Need: Capacity{MemoryMB: 60}}); r != nil {
		t.Fatal(r)
	}
	r := l.Admit(Request{Key: "b", Need: Capacity{MemoryMB: 60}})
	if r == nil || !strings.Contains(r.Reason, "memory: need 60MB, free 40MB of 100MB") || r.RetryAfter != DefaultRetryAfter ||
		!slices.Equal(r.Causes, []string{"memory"}) {
		t.Fatalf("refusal: %+v", r)
	}
	if !strings.Contains(r.Error(), "retry after 30s") {
		t.Fatalf("error text: %v", r)
	}
	l.Force("c", Capacity{CPUs: 9, MemoryMB: 1})
	l.Release("a")
	l.Release("a")
	if u := l.Used(); u != (Capacity{CPUs: 9, MemoryMB: 1}) {
		t.Fatalf("used: %+v", u)
	}
}

func TestLedgerDisk(t *testing.T) {
	l := &Ledger{DiskMB: 10000}
	if r := l.Admit(Request{Key: "a", Need: Capacity{DiskMB: 6000}}); r != nil {
		t.Fatal(r)
	}
	r := l.Admit(Request{Key: "b", Need: Capacity{DiskMB: 6000}})
	if r == nil || !strings.Contains(r.Reason, "disk: need 6000MB, free 4000MB of 10000MB") || !slices.Equal(r.Causes, []string{"disk"}) {
		t.Fatalf("refusal: %+v", r)
	}
	if u := l.Used(); u != (Capacity{DiskMB: 6000}) {
		t.Fatalf("used: %+v", u)
	}
}

func TestClientQuota(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		cl := c.Clients["wisp"]
		cl.MaxSandboxes = 2
		c.Clients["wisp"] = cl
		c.RetryAfter = 3 * time.Second
	})
	f.create("wisp", execJob("a"))
	f.create("wisp", agentJob("b"))
	_, _, err := f.hub.Create(bg, "wisp", execJob("c"))
	var ref *Refusal
	if !errors.As(err, &ref) || ref.Reason != "client quota: 2 of 2 sandboxes in use" || ref.RetryAfter != 3*time.Second {
		t.Fatalf("client quota: %v", err)
	}
	f.create("ci", agentJob("c")) // another client's quota is separate
}

func TestProfileQuotaAcrossClients(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		p := c.Profiles["agent"]
		p.MaxSandboxes = 1
		c.Profiles["agent"] = p
	})
	f.create("ci", agentJob("a"))
	_, _, err := f.hub.Create(bg, "wisp", agentJob("b"))
	var ref *Refusal
	if !errors.As(err, &ref) || !strings.Contains(ref.Reason, `profile "agent" quota: 1 of 1`) || ref.RetryAfter != DefaultRetryAfter {
		t.Fatalf("profile quota: %v", err)
	}
}

// EvictLRU (wisp's warm pool): a full quota evicts the least recently used
// idle sandbox of the profile instead of refusing.
func TestQuotaEvictsLRU(t *testing.T) {
	f := newFixture(t, func(c *Config) {
		p := c.Profiles["exec"]
		p.MaxSandboxes, p.EvictLRU = 2, true
		c.Profiles["exec"] = p
	})
	ev, err := f.hub.Events(bg, "wisp")
	if err != nil {
		t.Fatal(err)
	}
	f.create("wisp", execJob("old"))
	f.clock.Add(time.Second)
	f.create("wisp", execJob("new"))
	f.clock.Add(time.Second)
	if err := f.run("wisp", "exec.old"); err != nil { // old is now the most recent
		t.Fatal(err)
	}
	f.create("wisp", execJob("third"))
	if got := f.handles("wisp"); !slices.Equal(got, []string{"exec.old", "exec.third"}) {
		t.Fatalf("after eviction: %v", got)
	}
	if e := recv(t, ev); e.Kind != EventEvicted || e.Handle != "exec.new" {
		t.Fatalf("event: %+v", e)
	}
}

// With every candidate busy (exec in flight), eviction can't help: refuse.
func TestQuotaEvictNeverTakesBusySandbox(t *testing.T) {
	release := make(chan struct{})
	f := newFixture(t, func(c *Config) {
		p := c.Profiles["exec"]
		p.MaxSandboxes, p.EvictLRU = 1, true
		c.Profiles["exec"] = p
		b, _ := c.Registry.Get("strong")
		b.(*sandboxtest.Backend).Handler = func(context.Context, sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
			<-release
			return sandbox.ExitStatus{}, nil
		}
	})
	h := f.create("wisp", execJob("busy"))
	p, err := f.hub.Exec(bg, "wisp", h, sandbox.ProcessSpec{Args: []string{"x"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.hub.Create(bg, "wisp", execJob("b")); !errors.Is(err, ErrAdmission) {
		t.Fatalf("want refusal, got %v", err)
	}
	close(release)
	if _, err := p.Wait(bg); err != nil {
		t.Fatal(err)
	}
	f.create("wisp", execJob("b"))
}

// The resolved image, the profile's named network and DNS reach the spec.
func TestCreateSpecImageNetworkDNS(t *testing.T) {
	var got sandbox.Spec
	f := newFixture(t, func(c *Config) {
		p := c.Profiles["agent"]
		p.Image, p.Network, p.DNS = "runner:1", "gha-ci", []string{"10.213.0.1"}
		p.Overridable = Overrides{Fields: map[string]Bound{keyImage: {Allow: []string{"runner:2"}}}}
		p.Prepare = func(_ context.Context, _ Resolved, s *sandbox.Spec) error { got = *s; return nil }
		c.Profiles["agent"] = p
	})
	f.create("ci", agentJob("a"))
	if got.Image != "runner:1" || got.Network != "gha-ci" || !slices.Equal(got.DNS, []string{"10.213.0.1"}) {
		t.Fatalf("spec: %+v", got)
	}
	j := agentJob("b")
	j.Start.Image = "runner:2"
	f.create("ci", j)
	if got.Image != "runner:2" {
		t.Fatalf("override image: %q", got.Image)
	}
}
