// Package services is the GitHub adapter's host services, ported from
// runbox 1.0 (cmd/runbox dns, registry-cache; RFC 012 slice 5): the runner
// DNS forwarder (dnsfwd) and the registry cache (regcache), each run as its
// own unit from the adapter's binary (`sandbox-adapter-gha dns`,
// `sandbox-adapter-gha registry-cache`). The adapter talks to them over
// their control sockets (hostsvc).
package services

import (
	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/hostnet"
)

// hostDNSOf is the host's own resolvers (the forwarder's default upstreams);
// tests replace it.
var hostDNSOf = hostnet.HostDNS

// AnyForwarder: some profile's runners use the DNS forwarder.
func AnyForwarder(res *config.Resolved) bool {
	for _, p := range res.Profiles {
		if p.Run.UsesForwarder() {
			return true
		}
	}
	return false
}

// clientIDs is a profile's identity in the forwarder's per-client stats.
func clientIDs(p config.Profile) (profile, scaleSet, driver string) {
	return p.MetricsName(), p.Config.Name, p.Driver
}
