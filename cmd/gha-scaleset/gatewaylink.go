package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/gateway"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/scaler"
)

// gatewayLink is the daemon side of the registry gateway (rfc GHA-006): one
// control-socket client for all profiles, and a periodic re-sync of every
// live runner token (after a gateway restart, or if a register call failed).
// A nil *gatewayLink means "no gateway"; all methods are nil-safe.
type gatewayLink struct {
	c      *gateway.Client
	listen string
	log    *slog.Logger

	mu      sync.Mutex
	scalers []*scaler.Scaler
}

func newGatewayLink(res *config.Resolved, log *slog.Logger) *gatewayLink {
	if !res.Gateway.Enabled {
		return nil
	}
	return &gatewayLink{c: gateway.NewClient(res.Gateway.Control), listen: res.Gateway.Listen, log: log.With("component", "gateway-link")}
}

func (g *gatewayLink) url() string {
	if g == nil {
		return ""
	}
	return "http://" + g.listen
}

// client returns the control client for a profile that routes registries
// through the gateway (nil otherwise: that profile's runners pull directly).
func (g *gatewayLink) client(p config.Profile) scaler.Gateway {
	if g == nil || len(p.Run.Registries) == 0 {
		return nil
	}
	return g.c
}

func (g *gatewayLink) registries(p config.Profile) []string {
	if g == nil {
		return nil
	}
	out := make([]string, 0, len(p.Run.Registries))
	for _, r := range p.Run.Registries {
		out = append(out, gateway.NormRegistry(r))
	}
	return out
}

func (g *gatewayLink) track(s *scaler.Scaler) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.scalers = append(g.scalers, s)
	g.mu.Unlock()
}

// syncOnce pushes the full set of live runner tokens to the gateway.
func (g *gatewayLink) syncOnce(ctx context.Context) error {
	g.mu.Lock()
	scs := append([]*scaler.Scaler{}, g.scalers...)
	g.mu.Unlock()
	toks := []string{}
	for _, s := range scs {
		toks = append(toks, s.GatewayTokens()...)
	}
	return g.c.Sync(ctx, toks)
}

// syncLoop re-syncs every 30s; logs only on state changes (up <-> down).
func (g *gatewayLink) syncLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	up := true
	for {
		err := g.syncOnce(ctx)
		switch {
		case err != nil && up:
			g.log.Warn("registry gateway unreachable; runners pull directly from registries until it is back", "err", err)
			up = false
		case err == nil && !up:
			g.log.Info("registry gateway reachable again; runner tokens re-synced")
			up = true
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// probeGateway checks the control socket and the runner-facing API: it
// registers a throwaway token, asks for the /v2/ ping and (if any profile
// routes a registry) a manifest HEAD of a tiny public image, then unregisters.
func probeGateway(ctx context.Context, res *config.Resolved, log *slog.Logger) error {
	c := gateway.NewClient(res.Gateway.Control)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := c.Stats(ctx); err != nil {
		return fmt.Errorf("control socket %s: %w", res.Gateway.Control, err)
	}
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	tok := "probe-" + base64.RawURLEncoding.EncodeToString(b)
	if err := c.Register(ctx, tok); err != nil {
		return err
	}
	defer func() { _ = c.Unregister(context.WithoutCancel(ctx), tok) }()
	base := "http://" + res.Gateway.Listen
	hc := &http.Client{Timeout: 15 * time.Second}
	get := func(method, url string) (int, error) {
		req, _ := http.NewRequestWithContext(ctx, method, url, nil)
		req.Header.Set("Accept", "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json")
		resp, err := hc.Do(req)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, err := get(http.MethodGet, base+"/v2/"); err != nil || code != 200 {
		return fmt.Errorf("runner API %s/v2/: %d %v", base, code, err)
	}
	probe := map[string]string{"docker.io": "library/busybox/manifests/latest", "ghcr.io": "containerd/busybox/manifests/1.36"}
	for _, p := range res.Profiles {
		for _, r := range p.Run.Registries {
			path, ok := probe[gateway.NormRegistry(r)]
			if !ok {
				continue
			}
			code, err := get(http.MethodHead, base+"/v2/r/"+tok+"/"+gateway.NormRegistry(r)+"/"+path)
			if err != nil || code != 200 {
				return fmt.Errorf("pull probe %s via gateway: %d %v", r, code, err)
			}
			log.Debug("gateway pull probe ok", "registry", r)
			return nil // one registry is enough to prove the path
		}
	}
	return nil
}
