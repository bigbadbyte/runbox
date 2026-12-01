package dockernet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/docker/docker/api/types/network"
	dockerclient "github.com/docker/docker/client"

	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
)

var bg = context.Background()

// engine is a fake Engine API with a fixed set of networks.
type engine struct {
	mu      sync.Mutex
	nets    map[string]network.Inspect
	created []network.CreateRequest
	fail    bool
}

func (e *engine) serve(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	defer e.mu.Unlock()
	path := r.URL.Path[strings.Index(r.URL.Path[1:], "/")+1:] // drop /v1.51
	switch {
	case e.fail:
		http.Error(w, `{"message":"boom"}`, http.StatusInternalServerError)
	case r.Method == http.MethodGet && path == "/networks":
		var out []network.Summary
		for _, n := range e.nets {
			out = append(out, n)
		}
		_ = json.NewEncoder(w).Encode(out)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/networks/"):
		n, ok := e.nets[strings.TrimPrefix(path, "/networks/")]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"network not found"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(n)
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/containers/"):
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/containers/"), "/json")
		ips := map[string]string{"c1": "10.213.0.7", "c6": "fd00::7"}
		if id == "gone" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"no such container"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Id": id, "NetworkSettings": map[string]any{
			"Networks": map[string]any{"gha-ci": map[string]any{"IPAddress": ips[id]}}}})
	case r.Method == http.MethodPost && path == "/networks/create":
		var req network.CreateRequest
		_ = json.NewDecoder(r.Body).Decode(&req)
		e.created = append(e.created, req)
		_, _ = w.Write([]byte(`{"Id":"abc"}`))
	default:
		http.NotFound(w, r)
	}
}

func newEngine(t *testing.T) (*engine, *Docker) {
	t.Helper()
	e := &engine{nets: map[string]network.Inspect{
		"gha-ci": {Name: "gha-ci", ID: "0123456789abcdef", Driver: "bridge",
			IPAM: network.IPAM{Config: []network.IPAMConfig{{Subnet: "fd00::/64"}, {Subnet: "10.213.0.0/24", Gateway: "10.213.0.1"}}}},
		"named": {Name: "named", Driver: "bridge", Options: map[string]string{"com.docker.network.bridge.name": "br-named"}, EnableIPv6: true},
		"ovl":   {Name: "ovl", Driver: "overlay", ID: "0123456789abcdef"},
	}}
	srv := httptest.NewServer(http.HandlerFunc(e.serve))
	t.Cleanup(srv.Close)
	d, err := New(dockerclient.WithHost("tcp://"+srv.Listener.Addr().String()), dockerclient.WithVersion("1.51"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return e, d
}

func TestInspect(t *testing.T) {
	_, d := newEngine(t)
	n, found, err := d.Inspect(bg, "gha-ci")
	if err != nil || !found || n.Subnet != "10.213.0.0/24" || n.Gateway != "10.213.0.1" || n.Bridge != "br-0123456789ab" || n.IPv6 {
		t.Fatalf("gha-ci: %+v %v %v", n, found, err)
	}
	if n, _, _ := d.Inspect(bg, "named"); n.Bridge != "br-named" || !n.IPv6 {
		t.Fatalf("named: %+v", n)
	}
	if n, _, _ := d.Inspect(bg, "ovl"); n.Bridge != "" {
		t.Fatalf("overlay has a bridge: %+v", n)
	}
	if _, found, err := d.Inspect(bg, "nope"); found || err != nil {
		t.Fatalf("missing: %v %v", found, err)
	}
}

func TestSubnetsAndCreate(t *testing.T) {
	e, d := newEngine(t)
	subs, err := d.Subnets(bg)
	if err != nil || !strings.Contains(strings.Join(subs, ","), "10.213.0.0/24") {
		t.Fatalf("subnets %v %v", subs, err)
	}
	h := netfw.Host{Network: "new", Subnet: netip.MustParsePrefix("10.213.1.0/24"), Gateway: netip.MustParseAddr("10.213.1.1"), Bridge: "br-new"}
	if err := d.Create(bg, h); err != nil {
		t.Fatal(err)
	}
	c := e.created[0]
	if c.Name != "new" || c.Driver != "bridge" || c.Options["com.docker.network.bridge.enable_icc"] != "false" ||
		c.Labels[LabelManaged] != "true" || c.IPAM.Config[0].Gateway != "10.213.1.1" || *c.EnableIPv6 {
		t.Fatalf("create %+v", c)
	}
}

func TestErrors(t *testing.T) {
	e, d := newEngine(t)
	e.fail = true
	if _, _, err := d.Inspect(bg, "gha-ci"); err == nil {
		t.Fatal("inspect")
	}
	if _, err := d.Subnets(bg); err == nil {
		t.Fatal("subnets")
	}
	if _, err := New(dockerclient.WithHost("no-scheme")); err == nil {
		t.Fatal("bad host")
	}
}

func TestContainerIP(t *testing.T) {
	_, d := newEngine(t)
	if ip, err := d.ContainerIP(bg, "c1", "gha-ci"); err != nil || ip != netip.MustParseAddr("10.213.0.7") {
		t.Fatalf("c1: %v %v", ip, err)
	}
	for _, c := range []struct{ id, net string }{{"c1", "other"}, {"c6", "gha-ci"}, {"gone", "gha-ci"}} {
		if _, err := d.ContainerIP(bg, c.id, c.net); err == nil {
			t.Errorf("%s on %s: want error", c.id, c.net)
		}
	}
}
