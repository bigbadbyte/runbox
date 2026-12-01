package scaler

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/testutil"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

// recManager is a jobvol.Manager that records calls; fail[op] fails one.
type recManager struct {
	mu    sync.Mutex
	calls []string
	slots []string
	fail  map[string]error
}

func (m *recManager) rec(op, call string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, call)
	return m.fail[op]
}

func (m *recManager) Prepare(r string) error { return m.rec("prepare", "prepare "+r) }
func (m *recManager) Release(r string) error { return m.rec("release", "release "+r) }
func (m *recManager) Slots() ([]string, error) {
	return m.slots, m.rec("slots", "slots")
}
func (m *recManager) Attach(r, kind string, key []string, pid int) (string, error) {
	err := m.rec("attach", "attach "+r+" "+kind+" "+strings.Join(key, "/")+" "+strconv.Itoa(pid))
	return "/b/" + strings.Join(key, "/"), err
}

func (m *recManager) got() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.calls...)
}

func volFixture(t *testing.T, m jobvol.Manager) *fixture {
	t.Helper()
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.JobVolumes = JobVolumes{M: m, Kinds: []string{jobvol.KindRepo, jobvol.KindWorkflow}}
	})
	f.sc.SetOnline(true)
	return f
}

var ghJob = ci.Job{Owner: "acme", Repository: "app", WorkflowRef: "acme/app/.github/workflows/ci.yml@refs/heads/main"}

// Slots before the sandbox, attach of both kinds with the init pid on
// job start, release when the runner is gone.
func TestJobVolumesLifecycle(t *testing.T) {
	m := &recManager{}
	f := volFixture(t, m)
	f.event(ci.Event{Demand: 1})
	n := f.names()
	if len(n) != 1 || !slices.Equal(m.got(), []string{"prepare " + n[0]}) {
		t.Fatalf("%v %q", n, m.got())
	}
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n[0], Job: ghJob}}})
	f.sc.WaitAttach()
	pid := strconv.Itoa(sandboxtest.FakePid)
	want := []string{"prepare " + n[0], "attach " + n[0] + " repo acme/app " + pid, "attach " + n[0] + " workflow acme/app/ci " + pid}
	if got := m.got(); !slices.Equal(got[:3], want) {
		t.Fatalf("%q", got)
	}
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n[0]}}})
	if got := m.got(); !slices.Contains(got, "release "+n[0]) {
		t.Fatalf("not released: %q", got)
	}
}

// A failed prepare starts nothing and revokes; a failed create releases.
func TestJobVolumesStartFailures(t *testing.T) {
	m := &recManager{fail: map[string]error{"prepare": errors.New("eperm")}}
	f := volFixture(t, m)
	f.event(ci.Event{Demand: 1})
	if len(f.names()) != 0 || f.hubCount() != 0 || len(f.pool.revokes()) == 0 {
		t.Fatalf("started without slots: %v revokes %v", f.names(), f.pool.revokes())
	}
	m.fail = map[string]error{"release": errors.New("busy")}
	f.backend.CreateErr = errors.New("no")
	f.event(ci.Event{Demand: 1})
	if got := m.got(); !strings.HasPrefix(got[len(got)-1], "release ") {
		t.Fatalf("slots of a failed create kept: %q", got)
	}
}

// Attach failures are logged; the other kind is still attached.
func TestJobVolumesAttachFailures(t *testing.T) {
	m := &recManager{fail: map[string]error{"attach": errors.New("eperm")}}
	f := volFixture(t, m)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	bad := ghJob
	bad.WorkflowRef = "nonsense"
	f.event(ci.Event{Demand: 2, Started: []ci.RunnerJob{{Runner: n[0], Job: bad}}})
	f.sc.WaitAttach()
	attaches := 0
	for _, c := range m.got() {
		if strings.HasPrefix(c, "attach ") {
			attaches++
		}
	}
	if attaches != 1 {
		t.Fatalf("bad workflow ref still attached, or repo not tried: %q", m.got())
	}
	f.sc.pids = nil
	f.sc.attachKinds(bg, n[1], "x", ghJob, f.sc.o.JobVolumes.Kinds)
	if c := m.got(); strings.HasPrefix(c[len(c)-1], "attach "+n[1]) {
		t.Fatal("attached without a pid")
	}
}

func TestJobVolumesNeedPids(t *testing.T) {
	o := Options{Client: "c", Profile: "p", NamePrefix: "gha-", Contract: "github/v1", MaxRunners: 1,
		JobVolumes: JobVolumes{M: &recManager{}, Kinds: []string{jobvol.KindRepo}}}
	if _, err := New(o, &fakePool{}, noPids{}); err == nil {
		t.Fatal("per-job volumes without init pids")
	}
}

type noPids struct{ Sandboxes }

// Stale slots with this prefix and no runner go; others stay.
func TestCleanupStaleSlots(t *testing.T) {
	m := &recManager{}
	f := volFixture(t, m)
	f.event(ci.Event{Demand: 1})
	live := f.names()[0]
	m.slots = []string{live, "gha-acme-deadbeef", "other-12345678"}
	f.sc.CleanupStaleSlots()
	if got := m.got(); got[len(got)-1] != "release gha-acme-deadbeef" || slices.Contains(got, "release "+live) ||
		slices.Contains(got, "release other-12345678") {
		t.Fatalf("%q", got)
	}
	m.fail = map[string]error{"slots": errors.New("io")}
	before := len(m.got())
	f.sc.CleanupStaleSlots()
	if len(m.got()) != before+1 {
		t.Fatal("released after a failed listing")
	}
}

// Without job volumes nothing is called (and no pids are needed).
func TestJobVolumesOff(t *testing.T) {
	f := newFixture(t, nil)
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	f.sc.CleanupStaleSlots()
	f.sc.startAttach(context.Background(), &runner{}, ghJob, []string{"repo"}, time.Time{})
	f.sc.WaitAttach()
}

// The real Set under the scaler: slot dirs appear and go.
func TestJobVolumesWithSet(t *testing.T) {
	base := t.TempDir()
	set := jobvol.Set{M: &testutil.FakeMounter{}, Vols: []jobvol.Volume{{Kind: jobvol.KindRepo, Base: base, Mount: "/mnt/repo"}}}
	f := newFixture(t, func(o *Options, _ *hub.Config) {
		o.JobVolumes = JobVolumes{M: set, Kinds: set.Kinds()}
	})
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 1})
	n := f.names()[0]
	if _, err := os.Stat(filepath.Join(base, ".slots", n)); err != nil {
		t.Fatal(err)
	}
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n}}})
	if _, err := os.Stat(filepath.Join(base, ".slots", n)); !os.IsNotExist(err) {
		t.Fatal("slot left behind")
	}
}
