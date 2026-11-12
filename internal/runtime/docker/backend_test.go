package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/network"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
)

func TestSysboxRegistered(t *testing.T) {
	b, err := runtime.Get(SysboxName)
	if err != nil {
		t.Fatal(err)
	}
	c := b.Capabilities()
	if c.Isolation != runtime.IsolationContainerUserns || c.NestedNamespaces || !c.LiveVolumes || !c.Stats {
		t.Fatalf("sysbox caps %+v", c)
	}
	if b.(*Backend).OCIRuntime() != "sysbox-runc" {
		t.Fatal("oci runtime")
	}
}

// A backend whose client can't be opened fails every call with that error
// (no panic, no partial work).
func TestBackendClientError(t *testing.T) {
	b := NewBackend("x", Variant{OCIRuntime: "x"}, runtime.Capabilities{})
	b.dialOpts = func() (*Docker, error) { return nil, errors.New("no socket") }
	ctx := context.Background()
	c := runtime.Handle{Backend: "x", ID: "c"}
	errs := []error{b.Preflight(ctx, runtime.PreflightSpec{}), b.Wait(ctx, c), b.Remove(ctx, c, "o")}
	_, e := b.Start(ctx, runtime.RunnerSpec{})
	errs = append(errs, e)
	_, e = b.List(ctx, "o")
	errs = append(errs, e)
	_, e = b.CountManaged(ctx)
	errs = append(errs, e)
	_, e = b.ReadFile(ctx, c, "/f")
	errs = append(errs, e)
	_, e = b.Addr(ctx, c, "n")
	errs = append(errs, e)
	_, e = b.Attacher(ctx, c)
	errs = append(errs, e)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "docker client: no socket") {
			t.Errorf("call %d: %v", i, err)
		}
	}
}

// The backend delegates to the Docker adapter and sets its OCI runtime.
func TestBackendDelegates(t *testing.T) {
	e, d := newFakeEngine(t)
	b := NewBackend("rt-x", Variant{OCIRuntime: "oci-x"}, runtime.Capabilities{})
	b.UseClient(d)
	if got, _ := b.Client(); got != d {
		t.Fatal("UseClient not used")
	}
	var req container.CreateRequest
	e.on("POST /containers/create", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&req)
		writeJSON(w, http.StatusCreated, container.CreateResponse{ID: "cid1"})
	})
	e.on("POST /containers/cid1/start", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	ctx := context.Background()
	s := fullSpec()
	if h, err := b.Start(ctx, s); err != nil || h != (runtime.Handle{Backend: "rt-x", ID: "cid1"}) || req.HostConfig == nil || req.HostConfig.Runtime != "oci-x" {
		t.Fatalf("start %v %v runtime %+v", h, err, req.HostConfig)
	}
	cid1 := runtime.Handle{Backend: "rt-x", ID: "cid1"}
	e.onJSON("GET /containers/cid1/json", container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{Name: "/r", State: &container.State{Running: true, Pid: 99}},
		NetworkSettings:   &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{"gha": {IPAddress: "10.213.0.5"}}},
	})
	if p, err := b.Pid(ctx, cid1); err != nil || p != 99 {
		t.Fatalf("pid %d %v", p, err)
	}
	if a, err := b.Addr(ctx, cid1, "gha"); err != nil || a.String() != "10.213.0.5" {
		t.Fatalf("addr %v %v", a, err)
	}
	if f, err := b.Attacher(ctx, cid1); err != nil || f == nil {
		t.Fatalf("attacher %v", err)
	}
	e.onJSON("GET /containers/json", []container.Summary{})
	if n, err := b.CountManaged(ctx); err != nil || n != 0 {
		t.Fatalf("count %d %v", n, err)
	}
	e.onJSON("GET /containers/json", []container.Summary{{ID: "cid1", Names: []string{"/r"}, State: "running", Labels: map[string]string{LabelOwner: "o/ci", LabelManaged: "true"}}})
	if l, err := b.List(ctx, "o/ci"); err != nil || len(l) != 1 || l[0].Handle != cid1 {
		t.Fatalf("list %v %v", l, err)
	}
	if err := b.Preflight(ctx, runtime.PreflightSpec{Network: "gha", Image: "img"}); err == nil {
		t.Fatal("preflight against an engine without /info must fail")
	}
	if !e.called("GET /info") {
		t.Fatalf("preflight did not reach the engine: %v", e.requests())
	}
	_ = b.Wait(ctx, cid1)
	_, _ = b.ReadFile(ctx, cid1, "/run/x")
	if !e.called("POST /containers/cid1/wait") || !e.called("GET /containers/cid1/archive") {
		t.Fatalf("wait/readfile not delegated: %v", e.requests())
	}
}

// runc (rfc GHA-017): privileged, own anonymous volume for the nested
// /var/lib/docker unless the disk cap binds one; no per-job volumes.
func TestRuncVariant(t *testing.T) {
	b, err := runtime.Get(RuncName)
	if err != nil {
		t.Fatal(err)
	}
	c := b.Capabilities()
	if c.Isolation != runtime.IsolationContainer || c.LiveVolumes || !c.NestedNamespaces || b.(*Backend).OCIRuntime() != "runc" {
		t.Fatalf("runc caps %+v", c)
	}
	v := b.(*Backend).v
	hc := hostConfig(v, runtime.RunnerSpec{Network: "n"})
	if !hc.Privileged || len(hc.Mounts) != 1 || hc.Mounts[0].Type != "volume" || hc.Mounts[0].Target != "/var/lib/docker" {
		t.Fatalf("runc host config: privileged=%v mounts=%+v", hc.Privileged, hc.Mounts)
	}
	capped := hostConfig(v, runtime.RunnerSpec{Network: "n", DiskDocker: "/d/docker"})
	if len(capped.Mounts) != 1 || capped.Mounts[0].Type != "bind" || capped.Mounts[0].Source != "/d/docker" {
		t.Fatalf("capped runc must bind the disk image only: %+v", capped.Mounts)
	}
	if sb := hostConfig(Variant{OCIRuntime: "sysbox-runc"}, runtime.RunnerSpec{Network: "n"}); sb.Privileged || len(sb.Mounts) != 0 {
		t.Fatalf("sysbox host config changed: %+v", sb)
	}
}
