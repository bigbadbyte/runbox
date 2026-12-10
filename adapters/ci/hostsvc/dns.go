package hostsvc

import (
	"context"
	"net/http"
	"net/netip"
	"time"
)

// DNSClient is one runner as the DNS forwarder sees it: its metrics labels
// and AAAA policy. Runners it doesn't know still get answers (any source on
// the runner subnet), with the forwarder's default policy.
type DNSClient struct {
	Profile  string `json:"profile"`
	ScaleSet string `json:"scaleSet"`
	Driver   string `json:"driver"`
	AAAA     string `json:"aaaa"`
}

// AAAA policies the forwarder knows.
var AAAAPolicies = []string{"onlyIfNoA", "pass", "strip"}

// DNSControl talks to the forwarder's control socket:
//
//	PUT    /clients/<ip>   body DNSClient: register one runner
//	DELETE /clients/<ip>   unregister
//	PUT    /clients        body {"<ip>": DNSClient, ...}: replace the set
//
// The socket is 0660, group gha-dns.
type DNSControl struct{ s sock }

// NewDNSControl returns a client for the control socket at path.
func NewDNSControl(path string) *DNSControl {
	return &DNSControl{s: newSock(path, "dns", "dns forwarder", 5*time.Second)}
}

// Register adds (or updates) one runner.
func (c *DNSControl) Register(ctx context.Context, ip netip.Addr, cl DNSClient) error {
	return c.s.do(ctx, http.MethodPut, "/clients/"+ip.String(), cl)
}

// Unregister removes one runner.
func (c *DNSControl) Unregister(ctx context.Context, ip netip.Addr) error {
	return c.s.do(ctx, http.MethodDelete, "/clients/"+ip.String(), nil)
}

// Sync replaces the forwarder's client set.
func (c *DNSControl) Sync(ctx context.Context, all map[netip.Addr]DNSClient) error {
	m := make(map[string]DNSClient, len(all))
	for ip, cl := range all {
		m[ip.String()] = cl
	}
	return c.s.do(ctx, http.MethodPut, "/clients", m)
}
