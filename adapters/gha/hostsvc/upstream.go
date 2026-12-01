package hostsvc

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
)

// Ported from gha-scaleset internal/dnsfwd (servers.go): the dns.upstreams
// check config needs. The forwarder itself is the gha-dns service.

// UpstreamHost is the upstream list entry meaning "what the host uses".
const UpstreamHost = "host"

// ParseUpstream validates one dns.upstreams entry: "host" or an IPv4
// address with an optional port (hostnames are refused: they would need
// DNS to find DNS).
func ParseUpstream(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == UpstreamHost {
		return s, nil
	}
	host, port := s, "53"
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = h, p
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || !ip.Is4() {
		return "", fmt.Errorf("dns.upstreams: %q is not \"host\" or an IPv4 address[:port] (hostnames are refused)", s)
	}
	if ip.IsLoopback() || ip.IsUnspecified() {
		return "", fmt.Errorf("dns.upstreams: %q is a loopback/unspecified address (the host's stub resolver: use \"host\", which reads its uplinks)", s)
	}
	return net.JoinHostPort(ip.String(), port), nil
}

// AAAAPolicy reports whether name is a forwarder AAAA policy (dnsfwd.Policy != nil).
func AAAAPolicy(name string) bool { return slices.Contains(AAAAPolicies, name) }
