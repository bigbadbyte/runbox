package hub

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
)

// specs records every spec the "exec" profile's Prepare sees.
func specs(c *Config) *[]sandbox.Spec {
	var got []sandbox.Spec
	p := c.Profiles["exec"]
	p.Prepare = func(_ context.Context, _ Resolved, s *sandbox.Spec) error { got = append(got, *s); return nil }
	c.Profiles["exec"] = p
	return &got
}

// A service joins the network of the client's job sandbox, on its backend,
// runs the image's init and gets no network, DNS or hosts of its own.
func TestCreateServiceSharesNetwork(t *testing.T) {
	var got *[]sandbox.Spec
	f := newFixture(t, func(c *Config) {
		got = specs(c)
		p := c.Profiles["exec"]
		p.Network, p.DNS = "gha-ci", []string{"10.0.0.1"}
		c.Profiles["exec"] = p
	})
	job := execJob("job")
	job.Start.Hosts = []Host{{Name: "db", Addr: "127.0.0.1"}}
	jh := f.create("wisp", job)
	svc := execJob("svc")
	svc.Start.Service, svc.Start.NetworkOf = true, string(jh)
	_, res, err := f.hub.Create(bg, "wisp", svc)
	if err != nil {
		t.Fatal(err)
	}
	checkShared(t, (*got)[0], (*got)[1], jh)
	if res.Backend != "strong" || res.NetworkOf != jh || !res.Service {
		t.Fatalf("resolved: %+v", res)
	}
}

func checkShared(t *testing.T, j, s sandbox.Spec, jh Handle) {
	t.Helper()
	if !slices.Equal(j.Hosts, []sandbox.HostEntry{{Name: "db", Addr: "127.0.0.1"}}) || j.ShareNetwork != "" || j.Network != "gha-ci" {
		t.Fatalf("job spec: %+v", j)
	}
	if !s.ImageInit || s.ShareNetwork != string(jh) || s.Network != "" || s.DNS != nil || s.Hosts != nil {
		t.Fatalf("service spec: %+v", s)
	}
}

func TestCreateServiceErrors(t *testing.T) {
	f := newFixture(t, func(c *Config) { c.Profiles["exec"].Overridable.Fields[keyRuntime] = Bound{Allow: []string{"strong"}} })
	svc := execJob("svc")
	svc.Start.NetworkOf = "exec.missing"
	if _, _, err := f.hub.Create(bg, "wisp", svc); !errors.Is(err, sandbox.ErrNotFound) || !strings.Contains(err.Error(), "start.networkOf") {
		t.Fatalf("missing: %v", err)
	}
	ag := f.create("ci", agentJob("a")) // another client's sandbox
	svc.Start.NetworkOf = string(ag)
	if _, _, err := f.hub.Create(bg, "wisp", svc); !errors.Is(err, sandbox.ErrNotFound) {
		t.Fatalf("foreign: %v", err)
	}
	mine := f.create("wisp", agentJob("b")) // on "weak"
	j := execJob("svc")
	j.Start.Runtime, j.Start.NetworkOf = "strong", string(mine)
	if _, _, err := f.hub.Create(bg, "wisp", j); !errors.Is(err, sandbox.ErrUnsupported) || !strings.Contains(err.Error(), `backend "weak"`) {
		t.Fatalf("other backend: %v", err)
	}
}

func TestJobValidateStart(t *testing.T) {
	j := execJob("a")
	j.Start.NetworkOf = "bad handle"
	j.Start.Hosts = []Host{{Name: "-x", Addr: "127.0.0.1"}, {Name: "db", Addr: "nope"}}
	wantViolations(t, j.Validate(), "start.networkOf", "start.hosts:", "start.hosts[0]", "start.hosts[1]")
	j.Start = StartPart{Hosts: []Host{{Name: "db", Addr: "::1"}}, NetworkOf: ""}
	if err := j.Validate(); err != nil {
		t.Fatal(err)
	}
}

// A service is never idle-swept; it goes once its network's sandbox is gone.
func TestServiceLivesWithItsNetwork(t *testing.T) {
	f := newFixture(t, nil)
	ev, _ := f.hub.Events(bg, "wisp")
	jh := f.create("wisp", execJob("job"))
	svc := execJob("svc")
	svc.Start.Service, svc.Start.NetworkOf = true, string(jh)
	sh := f.create("wisp", svc)
	f.clock.Add(50 * time.Second)
	if err := f.run("wisp", jh); err != nil {
		t.Fatal(err)
	}
	f.clock.Add(30 * time.Second) // the service is 80 s idle, the job 30 s
	f.hub.Sweep(bg)
	if got := f.handles("wisp"); len(got) != 2 {
		t.Fatalf("swept: %v", got)
	}
	if err := f.hub.Delete(bg, "wisp", jh); err != nil {
		t.Fatal(err)
	}
	f.hub.Sweep(bg)
	if got := f.handles("wisp"); len(got) != 0 {
		t.Fatalf("service kept: %v", got)
	}
	if e := recv(t, ev); e.Handle != sh || e.Detail != "network sandbox exec.job gone" {
		t.Fatalf("event: %+v", e)
	}
}
