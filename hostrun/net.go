package hostrun

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
)

// HolderIf is the holder's interface on its one engine network.
const HolderIf = "eth0"

// resolvConf is the sandbox's resolv.conf. With a user namespace the
// sandbox has its own network namespace (the holder's interface moves in,
// sp.Net) and uses its DNS list (the engine's embedded resolver isn't
// reachable there). Without, the holder's file (same DNS as a container),
// else the DNS list. An empty list means the host's resolvers.
func (b *Backend) resolvConf(ctx context.Context, st start, sp *rootplan.Spec) (string, error) {
	var rc string
	if b.cfg.Userns {
		n, err := b.netSpec(ctx, st)
		if err != nil {
			return "", err
		}
		sp.Net, rc = n, b.dnsConf(st.s.DNS)
	} else if fr, ok := b.cfg.Engine.(engine.FileReader); ok {
		if f, err := fr.ReadFile(ctx, st.id, "/etc/resolv.conf"); err == nil {
			rc = string(f)
		}
	}
	if strings.TrimSpace(rc) == "" {
		rc = b.dnsConf(st.s.DNS)
	}
	if rc == "" {
		return "", errors.New("no DNS server (no DNS list, and no host upstream resolver)")
	}
	return rc, nil
}

func (b *Backend) dnsConf(dns []string) string {
	var out strings.Builder
	for _, s := range dns {
		out.WriteString("nameserver " + s + "\n")
	}
	if len(dns) == 0 && b.cfg.HostDNS != nil {
		for _, ip := range b.cfg.HostDNS() {
			out.WriteString("nameserver " + ip.String() + "\n")
		}
	}
	return out.String()
}

// netSpec: the holder's interface, address, prefix and gateway.
func (b *Backend) netSpec(ctx context.Context, st start) (*rootplan.NetSpec, error) {
	nw := b.cfg.Engine.(engine.Networker)
	network := string(st.s.EffectiveNetwork())
	gw, plen, err := nw.NetworkConfig(ctx, network)
	if err != nil {
		return nil, fmt.Errorf("userns network: %w", err)
	}
	ip, err := nw.ContainerIP(ctx, st.id, network)
	if err != nil {
		return nil, fmt.Errorf("userns address: %w", err)
	}
	return &rootplan.NetSpec{If: HolderIf, IP: ip.String(), PrefixLen: plen, GW: gw.String()}, nil
}
