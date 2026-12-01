package docker

import (
	"bytes"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	dockerspec "github.com/moby/docker-image-spec/specs-go/v1"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
)

func TestImageConfig(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /images/r:1/json", image.InspectResponse{ID: "sha256:abc", Config: &dockerspec.DockerOCIImageConfig{
		ImageConfig: ocispec.ImageConfig{Env: []string{"PATH=/bin"}, Entrypoint: []string{"/init"}, Cmd: []string{"run"}, Labels: map[string]string{"a": "b"}},
	}})
	ic, err := d.ImageConfig(bg, "r:1")
	if err != nil || ic.ID != "sha256:abc" || !slices.Equal(ic.Entrypoint, []string{"/init"}) || !slices.Equal(ic.Cmd, []string{"run"}) ||
		!slices.Equal(ic.Env, []string{"PATH=/bin"}) || ic.Labels["a"] != "b" {
		t.Fatalf("%+v %v", ic, err)
	}
	e.onJSON("GET /images/bare/json", image.InspectResponse{ID: "sha256:b"})
	if ic, err := d.ImageConfig(bg, "bare"); err != nil || ic.ID != "sha256:b" {
		t.Fatalf("bare %+v %v", ic, err)
	}
	if _, err := d.ImageConfig(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

// Export creates a container, streams its export and removes it.
func TestExportImage(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("POST /containers/create", container.CreateResponse{ID: "x1"})
	e.on("GET /containers/x1/export", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("TAR")) })
	e.on("DELETE /containers/x1", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	var buf bytes.Buffer
	if err := d.ExportImage(bg, "r:1", &buf); err != nil || buf.String() != "TAR" {
		t.Fatalf("%q %v", buf.String(), err)
	}
	if _, ok := e.called("DELETE /containers/x1"); !ok {
		t.Fatal("export container left")
	}
	if b := e.body("POST /containers/create"); !strings.Contains(b, `"Image":"r:1"`) || !strings.Contains(b, `"NetworkMode":"none"`) {
		t.Fatalf("create %s", b)
	}
	e.onJSON("POST /containers/create", container.CreateResponse{ID: "x2"})
	if err := d.ExportImage(bg, "r:1", &buf); err == nil {
		t.Fatal("export error lost")
	}
	e.onStatus("POST /containers/create", http.StatusNotFound)
	if err := d.ExportImage(bg, "gone", &buf); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing image: %v", err)
	}
	e.onJSON("POST /containers/create", container.CreateResponse{ID: "x3"})
	e.on("GET /containers/x3/export", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = w.Write([]byte("short"))
	})
	if err := d.ExportImage(bg, "r:1", &buf); err == nil {
		t.Fatal("truncated export accepted")
	}
}

func TestContainerIP(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /containers/h/json", container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{ID: "h"},
		NetworkSettings: &container.NetworkSettings{Networks: map[string]*network.EndpointSettings{
			"runners": {IPAddress: "10.9.0.5"}, "bad": {IPAddress: "x"},
		}},
	})
	if ip, err := d.ContainerIP(bg, "h", "runners"); err != nil || ip.String() != "10.9.0.5" {
		t.Fatalf("%v %v", ip, err)
	}
	for _, n := range []string{"bad", "other"} {
		if _, err := d.ContainerIP(bg, "h", n); err == nil {
			t.Fatalf("%s: no error", n)
		}
	}
	if _, err := d.ContainerIP(bg, "gone", "runners"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}

func TestNetworkConfig(t *testing.T) {
	e, d := newFakeEngine(t)
	e.onJSON("GET /networks/runners", network.Inspect{IPAM: network.IPAM{Config: []network.IPAMConfig{
		{Subnet: "fd00::/64", Gateway: "fd00::1"}, {Subnet: "10.9.0.0/24", Gateway: "10.9.0.1"},
	}}})
	if gw, n, err := d.NetworkConfig(bg, "runners"); err != nil || gw.String() != "10.9.0.1" || n != 24 {
		t.Fatalf("%v %d %v", gw, n, err)
	}
	e.onJSON("GET /networks/badgw", network.Inspect{IPAM: network.IPAM{Config: []network.IPAMConfig{{Subnet: "10.9.0.0/24", Gateway: "x"}}}})
	if _, _, err := d.NetworkConfig(bg, "badgw"); err == nil {
		t.Fatal("bad gateway accepted")
	}
	e.onJSON("GET /networks/v6", network.Inspect{IPAM: network.IPAM{Config: []network.IPAMConfig{{Subnet: "fd00::/64"}}}})
	if _, _, err := d.NetworkConfig(bg, "v6"); err == nil {
		t.Fatal("no IPv4 subnet accepted")
	}
	if _, _, err := d.NetworkConfig(bg, "gone"); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
}
