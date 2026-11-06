package main

import (
	"testing"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
)

// A nil link (gateway disabled) or a profile without registries must yield a
// truly nil scaler.Gateway interface (not a typed nil), so the scaler skips
// the gateway entirely.
func TestGatewayLinkNilSafety(t *testing.T) {
	var g *gatewayLink
	var p config.Profile
	p.Config = config.Default()
	if g.client(p) != nil || g.url() != "" || g.registries(p) != nil {
		t.Fatal("nil link must disable the gateway")
	}
	g.track(nil) // must not panic
	link := &gatewayLink{listen: "10.213.0.1:5500"}
	if link.client(p) != nil {
		t.Fatal("profile without runner.registries must not get a gateway client")
	}
	p.Run.Registries = []string{"GHCR.io", "docker.io"}
	if link.url() != "http://10.213.0.1:5500" || len(link.registries(p)) != 2 || link.registries(p)[0] != "ghcr.io" {
		t.Fatalf("url=%s registries=%v", link.url(), link.registries(p))
	}
}
