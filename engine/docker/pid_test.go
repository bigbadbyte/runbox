package docker

import (
	"errors"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/mount"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

// Pid is the running container's init pid; a stopped one is ErrStopped, a
// missing one engine.ErrNotFound.
func TestPid(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /containers/up/json", container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: "u", State: &container.State{Running: true, Pid: 4242}},
	})
	if pid, err := d.Pid(bg, "up"); err != nil || pid != 4242 {
		t.Fatalf("%d %v", pid, err)
	}
	e.onJSON("GET /containers/down/json", container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: "d", State: &container.State{}},
	})
	if _, err := d.Pid(bg, "down"); !errors.Is(err, sandbox.ErrStopped) {
		t.Fatalf("stopped: %v", err)
	}
	if _, err := d.Pid(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

// A receiving mount is an rslave bind; others keep Docker's default.
func TestBindMountsReceive(t *testing.T) {
	ms := bindMounts([]sandbox.Mount{{Source: "/a", Target: "/b"}, {Source: "/s", Target: "/mnt/repo", Receive: true}})
	if ms[0].BindOptions != nil {
		t.Fatalf("plain mount: %+v", ms[0])
	}
	if ms[1].BindOptions == nil || ms[1].BindOptions.Propagation != mount.PropagationRSlave {
		t.Fatalf("receive mount: %+v", ms[1])
	}
}
