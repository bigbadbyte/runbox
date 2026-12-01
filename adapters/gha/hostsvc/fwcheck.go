package hostsvc

import (
	"context"
	"log/slog"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
)

// FirewallCheck checks every Every that the runner firewall still has the
// Want rules (gha-scaleset firewallCheckLoop, rfc GHA-015/018: another
// daemon on the same runner network rewrites the chain from its own
// config). It warns on change and reports through OK; it never re-adds
// rules (the root -setup-network step owns them).
type FirewallCheck struct {
	IPT   netfw.Runner
	Want  []netfw.Rule
	Every time.Duration
	OK    func(bool) // nil = no metric
	Log   *slog.Logger
}

// Run checks until ctx ends. If the chain can't be read (no CAP_NET_ADMIN,
// as for the unprivileged adapter), the check turns itself off: unknown is
// not "missing".
func (f FirewallCheck) Run(ctx context.Context) {
	if len(f.Want) == 0 {
		return
	}
	t := time.NewTicker(f.Every)
	defer t.Stop()
	okBefore := true
	for {
		miss, err := netfw.Missing(f.IPT, f.Want)
		switch {
		case err != nil:
			f.Log.Info("DNS forwarder firewall check off: can't read the runner firewall as this user "+
				"(gha_scaleset_dns_silent_clients shows runners that can't reach the forwarder)", "err", err)
			return
		case len(miss) > 0 && okBefore:
			f.Log.Warn("runner firewall no longer lets runners reach the DNS forwarder (another daemon on this runner network rewrote it? "+
				"rfc GHA-015); runners use the fallback; restart the adapter to restore", "missing", len(miss), "chain", netfw.ChainHost)
		case len(miss) == 0 && !okBefore:
			f.Log.Info("runner firewall opens the DNS forwarder again")
		}
		okBefore = len(miss) == 0
		if f.OK != nil {
			f.OK(okBefore)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
