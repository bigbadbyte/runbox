package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/system"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

var bg = context.Background()

type createBody struct {
	container.Config
	HostConfig container.HostConfig
}

func TestRunCreatesConfinedContainer(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("POST /containers/create", container.CreateResponse{ID: "abc"})
	e.on("POST /containers/abc/start", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	id, err := d.Run(bg, engine.Container{
		Name: "sandbox-o.n", Image: "img:1", Runtime: "sysbox-runc", Init: []string{"/init"}, TinyInit: true,
		Env: []string{"A=1"}, Hostname: "sandbox", Labels: map[string]string{"k": "v"}, Network: sandbox.NetworkNone,
		Mounts:   []sandbox.Mount{{Source: "/srv", Target: "/data", ReadOnly: true}},
		Limits:   sandbox.Limits{CPUMillis: 1500, MemoryBytes: 1 << 30, Pids: 64},
		ReadOnly: true,
	})
	if err != nil || id != "abc" {
		t.Fatalf("Run: %q %v", id, err)
	}
	if q, _ := e.called("POST /containers/create"); !strings.Contains(q, "name=sandbox-o.n") {
		t.Fatalf("query %q", q)
	}
	var b createBody
	if err := json.Unmarshal([]byte(e.body("POST /containers/create")), &b); err != nil {
		t.Fatal(err)
	}
	if b.Image != "img:1" || !slices.Equal(b.Entrypoint, []string{"/init"}) || b.Hostname != "sandbox" || b.Labels["k"] != "v" {
		t.Fatalf("config: %+v", b.Config)
	}
	checkHostConfig(t, b.HostConfig)
}

func checkHostConfig(t *testing.T, hc container.HostConfig) {
	t.Helper()
	if hc.Runtime != "sysbox-runc" || hc.NetworkMode != "none" || hc.Init == nil || !*hc.Init || !hc.ReadonlyRootfs {
		t.Fatalf("host config: %+v", hc)
	}
	checkResources(t, hc.Resources)
	checkNoPrivilege(t, hc)
	if len(hc.Mounts) != 1 || hc.Mounts[0].Source != "/srv" || !hc.Mounts[0].ReadOnly || hc.LogConfig.Config["max-size"] != "20m" {
		t.Fatalf("mounts/log: %+v", hc)
	}
}

func checkResources(t *testing.T, r container.Resources) {
	t.Helper()
	if r.NanoCPUs != 1_500_000_000 || r.Memory != 1<<30 || r.MemorySwap != 1<<30 || r.PidsLimit == nil || *r.PidsLimit != 64 {
		t.Fatalf("limits: %+v", r)
	}
}

func checkNoPrivilege(t *testing.T, hc container.HostConfig) {
	t.Helper()
	if hc.Privileged || len(hc.CapAdd) > 0 || hc.PidMode != "" || hc.IpcMode != "" || hc.UsernsMode != "" {
		t.Fatalf("privilege granted: %+v", hc)
	}
	if !slices.Equal(hc.SecurityOpt, []string{"no-new-privileges:true"}) || hc.RestartPolicy.Name != container.RestartPolicyDisabled {
		t.Fatalf("security/restart: %+v", hc)
	}
}

func TestRunNoLimitsLeavesDefaults(t *testing.T) {
	hc := hostConfig(engine.Container{})
	if hc.Memory != 0 || hc.MemorySwap != 0 || hc.PidsLimit != nil || hc.NanoCPUs != 0 || *hc.Init {
		t.Fatalf("defaults: %+v", hc)
	}
}

func TestRunFailures(t *testing.T) {
	e, d := newFakeEngine(t)
	if _, err := d.Run(bg, engine.Container{Name: "x", Image: "missing"}); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("create of a missing image: %v", err)
	}
	e.onJSON("POST /containers/create", container.CreateResponse{ID: "abc"})
	e.onStatus("POST /containers/abc/start", http.StatusInternalServerError)
	e.on("DELETE /containers/abc", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if _, err := d.Run(bg, engine.Container{Name: "x"}); err == nil || !strings.Contains(err.Error(), "start x") {
		t.Fatalf("start failure: %v", err)
	}
	if q, ok := e.called("DELETE /containers/abc"); !ok || !strings.Contains(q, "force=1") {
		t.Fatalf("failed container not removed: %q %v", q, ok)
	}
}

func TestInspect(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /containers/n/json", container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: "abc", Name: "/n", State: &container.State{Running: true}},
		Config:            &container.Config{Labels: map[string]string{"k": "v"}},
	})
	st, err := d.Inspect(bg, "n")
	if err != nil || st.ID != "abc" || st.Name != "n" || !st.Running || st.Labels["k"] != "v" {
		t.Fatalf("%+v %v", st, err)
	}
	e.onJSON("GET /containers/bare/json", container.InspectResponse{ContainerJSONBase: &container.ContainerJSONBase{ID: "b"}})
	if st, err := d.Inspect(bg, "bare"); err != nil || st.Running || st.Labels != nil {
		t.Fatalf("bare: %+v %v", st, err)
	}
	if _, err := d.Inspect(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestList(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /containers/json", []container.Summary{
		{ID: "a", Names: []string{"/one"}, Labels: map[string]string{"k": "v"}, State: container.StateRunning},
		{ID: "b", State: container.StateExited},
	})
	got, err := d.List(bg, map[string]string{"k": "v"})
	if err != nil || len(got) != 2 || got[0].Name != "one" || !got[0].Running || got[1].Running || got[1].Name != "" {
		t.Fatalf("%+v %v", got, err)
	}
	q, _ := e.called("GET /containers/json")
	vals, _ := url.ParseQuery(q)
	if vals.Get("all") != "1" || !strings.Contains(vals.Get("filters"), `"k=v"`) {
		t.Fatalf("query %q", q)
	}
	e.onStatus("GET /containers/json", http.StatusInternalServerError)
	if _, err := d.List(bg, nil); err == nil {
		t.Fatal("list error swallowed")
	}
}

func TestStopRemove(t *testing.T) {
	e, d := newFakeEngine(t)
	e.on("POST /containers/n/stop", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	e.on("DELETE /containers/n", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	if err := d.Stop(bg, "n", 1500*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if q, _ := e.called("POST /containers/n/stop"); q != "t=2" {
		t.Fatalf("stop query %q", q)
	}
	if err := d.Remove(bg, "n"); err != nil {
		t.Fatal(err)
	}
	if q, _ := e.called("DELETE /containers/n"); !strings.Contains(q, "force=1") || !strings.Contains(q, "v=1") {
		t.Fatalf("remove query %q", q)
	}
	if err := d.Stop(bg, "gone", 0); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("stop missing: %v", err)
	}
	if err := d.Remove(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("remove missing: %v", err)
	}
}

func TestWait(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("POST /containers/n/wait", container.WaitResponse{StatusCode: 137})
	if code, err := d.Wait(bg, "n"); err != nil || code != 137 {
		t.Fatalf("%d %v", code, err)
	}
	e.onJSON("POST /containers/bad/wait", container.WaitResponse{Error: &container.WaitExitError{Message: "oops"}})
	if _, err := d.Wait(bg, "bad"); err == nil || err.Error() != "oops" {
		t.Fatalf("wait error: %v", err)
	}
	if _, err := d.Wait(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestRuntimes(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /info", system.Info{Runtimes: map[string]system.RuntimeWithStatus{"sysbox-runc": {}, "runc": {}}})
	if got, err := d.Runtimes(bg); err != nil || !slices.Equal(got, []string{"runc", "sysbox-runc"}) {
		t.Fatalf("%v %v", got, err)
	}
	e.onStatus("GET /info", http.StatusInternalServerError)
	if _, err := d.Runtimes(bg); err == nil || !strings.Contains(err.Error(), "docker info") {
		t.Fatalf("info error: %v", err)
	}
}

func TestEnsureImage(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /images/have:1/json", image.InspectResponse{ID: "sha256:1"})
	if err := d.EnsureImage(bg, "have:1"); err != nil {
		t.Fatal(err)
	}
	if err := d.EnsureImage(bg, "want:1"); err == nil || !strings.Contains(err.Error(), "pulling it failed") {
		t.Fatalf("pull refused: %v", err)
	}
	pulled := false
	e.on("POST /images/create", func(w http.ResponseWriter, _ *http.Request) {
		pulled = true
		writeJSON(w, http.StatusOK, map[string]string{"status": "done"})
	})
	if err := d.EnsureImage(bg, "want:1"); err == nil || !pulled || !strings.Contains(err.Error(), "after the pull") {
		t.Fatalf("still missing after a pull: %v", err)
	}
	e.onJSON("GET /images/want:1/json", image.InspectResponse{ID: "sha256:2"})
	e.mu.Lock()
	inspect := e.handlers["GET /images/want:1/json"]
	calls := 0
	e.handlers["GET /images/want:1/json"] = func(w http.ResponseWriter, r *http.Request) {
		if calls++; calls == 1 {
			writeErr(w, http.StatusNotFound, "No such image")
			return
		}
		inspect(w, r)
	}
	e.mu.Unlock()
	if err := d.EnsureImage(bg, "want:1"); err != nil {
		t.Fatalf("pull: %v", err)
	}
	e.onStatus("GET /images/err:1/json", http.StatusInternalServerError)
	if err := d.EnsureImage(bg, "err:1"); err == nil || !strings.Contains(err.Error(), "inspect err:1") {
		t.Fatalf("inspect error: %v", err)
	}
}

func TestNewBadHost(t *testing.T) {
	t.Setenv("DOCKER_HOST", "::bad")
	if _, err := New(); err == nil {
		t.Fatal("bad DOCKER_HOST accepted")
	}
}
