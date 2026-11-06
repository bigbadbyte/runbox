package main

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/gateway"
)

// probeGateway against an in-process gateway (no upstream registries needed:
// no profile routes a registry, so it checks control socket + /v2/ only).
func TestProbeGatewayControlAndAPI(t *testing.T) {
	dir := t.TempDir()
	st, _ := gateway.OpenStore(filepath.Join(dir, "cache"), nil)
	rs := gateway.NewRunners()
	gw := gateway.New(gateway.Options{}, rs, st)
	pub, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "ctl.sock")
	ctl, err := gateway.ListenUnix(sock, 0o660)
	if err != nil {
		t.Fatal(err)
	}
	s1 := &http.Server{Handler: gateway.Public(gw, rs)}
	s2 := &http.Server{Handler: gateway.Control(rs, gw, st, nil)}
	go func() { _ = s1.Serve(pub) }()
	go func() { _ = s2.Serve(ctl) }()
	t.Cleanup(func() { s1.Close(); s2.Close() })

	res := &config.Resolved{Gateway: config.GatewayConfig{Enabled: true, Listen: pub.Addr().String(), Control: sock}}
	if err := probeGateway(context.Background(), res, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("probe: %v", err)
	}
	if rs.Len() != 0 {
		t.Fatal("probe token left registered")
	}
	res.Gateway.Control = filepath.Join(dir, "missing.sock")
	if err := probeGateway(context.Background(), res, slog.New(slog.DiscardHandler)); err == nil {
		t.Fatal("missing control socket must fail the probe")
	}
}
