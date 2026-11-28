package hub

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
)

func TestJobValidateListsEveryViolation(t *testing.T) {
	j := Job{APIVersion: "v0", Kind: "Pod", Mode: "batch", Profile: "", Name: "bad name",
		Live: LivePart{Volumes: []VolumeRef{{Kind: "repo", MountPath: "/cache"}, {Kind: "tmp"}, {Kind: "repo", MountPath: "rel"},
			{Kind: "repo", MountPath: "/a/../b"}, {Kind: "repo", MountPath: "/"}}}}
	wantViolations(t, j.Validate(), "apiVersion", "kind", "mode", "profile", "name", "live.volumes[1].kind",
		"live.volumes[2].mountPath", "live.volumes[3].mountPath", "live.volumes[4].mountPath")
}

func TestJobValidateModes(t *testing.T) {
	if err := execJob("a").Validate(); err != nil {
		t.Fatalf("exec job: %v", err)
	}
	if err := agentJob("a").Validate(); err != nil {
		t.Fatalf("agent job: %v", err)
	}
	j := agentJob("a")
	j.Agent.Contract = ""
	wantViolations(t, j.Validate(), "agent.contract")
	j = execJob(strings.Repeat("n", maxNameLen+1))
	wantViolations(t, j.Validate(), "name")
}

func TestResolveDefaults(t *testing.T) {
	f := newFixture(t, nil)
	r, err := Resolve("exec", f.cfg.Profiles["exec"], execJob("a"))
	if err != nil {
		t.Fatal(err)
	}
	if r.Mode != ModeExec || r.Resources.CPUs != 1 || r.Resources.MemoryMB != 512 || r.Idle != time.Minute || r.Max != time.Hour {
		t.Fatalf("defaults not applied: %+v", r)
	}
	if l := r.limits(); l.CPUMillis != 1000 || l.MemoryBytes != 512<<20 {
		t.Fatalf("limits: %+v", l)
	}
	r.Resources.CPUs = 0.57 // 0.57*1000 is 569.99… in float64
	if l := r.limits(); l.CPUMillis != 570 {
		t.Fatalf("cpu millis not rounded: %d", l.CPUMillis)
	}
}

func TestResolveOverridesInsideBounds(t *testing.T) {
	f := newFixture(t, nil)
	j := execJob("a")
	j.Start.Resources = &Resources{CPUs: 4, MemoryMB: 512}
	j.Start.Lifetime = &Lifetime{Idle: "10m"}
	j.Live = LivePart{Metrics: Metrics{Labels: map[string]string{"team": "x"}}, Volumes: []VolumeRef{{Kind: "repo"}}}
	r, err := Resolve("exec", f.cfg.Profiles["exec"], j)
	if err != nil {
		t.Fatal(err)
	}
	if r.Resources.CPUs != 4 || r.Idle != 10*time.Minute || r.Labels["team"] != "x" || len(r.Volumes) != 1 {
		t.Fatalf("overrides not applied: %+v", r)
	}
}

// Out of bounds is rejected with every violation; nothing is clamped.
func TestResolveOverridesOutOfBoundsListsEveryViolation(t *testing.T) {
	f := newFixture(t, nil)
	prio := 5
	j := execJob("a")
	j.Mode = ModeAgent
	j.Agent.Contract = "github/v1"
	j.Start = StartPart{
		Image: "alpine", Runtime: "weak", Priority: &prio,
		Resources: &Resources{CPUs: 8, MemoryMB: 4096, Pids: -1, DiskMB: 10},
		Lifetime:  &Lifetime{Idle: "1h", Max: "2h"},
	}
	j.Live = LivePart{Metrics: Metrics{Labels: map[string]string{"team": "x", "cost": "y"}}, Volumes: []VolumeRef{{Kind: "workflow"}}}
	_, err := Resolve("exec", f.cfg.Profiles["exec"], j)
	wantViolations(t, err,
		`mode: "agent", profile "exec" runs "exec"`,
		"image: not overridable", "runtime: not overridable",
		"resources.cpus: 8 exceeds max 4", "resources.memoryMB: 4096 exceeds max 2048",
		"resources.pids: -1 must not be negative", "resources.diskMB",
		"priority: not overridable",
		"lifetime.idle: 1h0m0s outside (0, 10m]", "lifetime.max: not overridable",
		`live.volumes[0].kind: "workflow" not allowed`, `live.metrics.labels: key "cost" not allowed`)
}

func TestResolveChoicesAndBadDuration(t *testing.T) {
	p := Profile{Backends: []string{"strong", "weak"}, Overridable: Overrides{Fields: map[string]Bound{
		keyRuntime: {Allow: []string{"weak"}}, keyImage: {Allow: []string{"alpine"}}, keyMax: {Max: "1h"},
	}}}
	j := execJob("a")
	j.Profile = "p"
	j.Start = StartPart{Runtime: "weak", Image: "alpine", Lifetime: &Lifetime{Max: "30m"}}
	r, err := Resolve("p", p, j)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.backends) != 1 || r.backends[0] != "weak" || r.Image != "alpine" || r.Max != 30*time.Minute {
		t.Fatalf("choices not applied: %+v", r)
	}
	j.Start = StartPart{Runtime: "strong", Image: "debian", Lifetime: &Lifetime{Max: "soon", Idle: "5m"}}
	_, err = Resolve("p", p, j)
	wantViolations(t, err, `image: "debian" not allowed`, `runtime: "strong" not allowed`,
		`lifetime.idle: not overridable`, `lifetime.max: "soon" is not a duration`)
}

func TestResolveWhenUsesTrustedJobFacts(t *testing.T) {
	yes := true
	p := Profile{Backends: []string{"weak"}, Overridable: Overrides{
		Fields: map[string]Bound{keyCPUs: {Max: "8"}},
		When:   &When{ProtectedRef: &yes, Fork: new(bool), Events: []string{"push"}},
	}}
	j := execJob("a")
	j.Profile = "p"
	j.Start.Resources = &Resources{CPUs: 2}
	j.Job = JobPart{ProtectedRef: true, Event: "push"}
	if _, err := Resolve("p", p, j); err != nil {
		t.Fatalf("matching facts: %v", err)
	}
	for _, facts := range []JobPart{{Event: "push"}, {ProtectedRef: true, Fork: true, Event: "push"}, {ProtectedRef: true, Event: "pull_request"}} {
		j.Job = facts
		_, err := Resolve("p", p, j)
		wantViolations(t, err, "only for matching jobs")
	}
}

func TestResolveInvalidJob(t *testing.T) {
	_, err := Resolve("exec", Profile{}, Job{})
	if !errors.Is(err, ErrInvalidJob) {
		t.Fatalf("want ErrInvalidJob, got %v", err)
	}
}

func TestProfileConfigChecks(t *testing.T) {
	f := newFixture(t, nil)
	bad := Profile{
		Mode: "batch", Image: "alpine",
		Overridable: Overrides{Fields: map[string]Bound{
			"gpu": {}, keyCPUs: {Max: "lots"}, keyIdle: {Max: "later"}, keyImage: {},
			keyRuntime: {Allow: []string{"kata"}},
		}},
	}
	cfg := f.cfg
	cfg.Profiles = map[string]Profile{"bad profile": bad, "ghost": {Backends: []string{"nope"}}}
	cfg.Clients = map[string]Client{"a": {Profiles: []string{"missing"}}, "b": {Owner: "x"}, "c": {Owner: "x"}}
	_, err := New(cfg)
	if !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	for _, want := range []string{
		"name must be", `mode "batch"`, "at least one required", `backend "nope" is not registered`,
		"image needs a Prepare hook", `"gpu" is not a known key`, `max "lots" must be a number`,
		`max "later" must be a duration`, "allow: at least one value", `runtime "kata" is not in the profile's backends`,
		`client "a": owner is required`, `profile "missing" is not defined`, `share owner "x"`,
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("config error lacks %q:\n%v", want, err)
		}
	}
	if _, err := New(Config{}); !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("nil registry: %v", err)
	}
}

func TestOverrideKeysSorted(t *testing.T) {
	keys := OverrideKeys()
	if len(keys) != len(overrideKeys) || keys[0] != keyImage {
		t.Fatalf("keys: %v", keys)
	}
}
