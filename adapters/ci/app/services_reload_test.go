package app

import (
	"net/netip"
	"testing"
)

// A reload re-resolves the profiles' resolvers (runner.dns.fallback is
// live) and adds or drops profiles.
func TestServicesReload(t *testing.T) {
	host := []netip.Addr{netip.MustParseAddr("192.0.2.53")}
	r := admRes(t, "name: acme\ndns: {enabled: true}\nrunner: {dns: {fallback: false}}\n")
	s, err := NewServices(bg, r, Host{goodNets(), host, (&svcs{}).controls(), nil}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.RunnerDNS("default"); len(got) != 1 {
		t.Fatalf("before %v", got)
	}
	r2 := admRes(t, "name: acme\ndns: {enabled: true}\nrunner: {dns: {fallback: true}}\naux: {big: {name: big, url: https://github.com/acme}}\n")
	if err := s.Reload(r2); err != nil {
		t.Fatal(err)
	}
	if got := s.RunnerDNS("default"); len(got) != 2 || got[1] != "192.0.2.53" {
		t.Fatalf("after %v", got)
	}
	if s.RunnerDNS("big") == nil {
		t.Fatal("added profile")
	}
	bad := admRes(t, "name: acme\ndns: {enabled: true, listen: '10.9.9.9:53'}\n")
	if err := s.Reload(bad); err == nil {
		t.Fatal("endpoint off the gateway")
	}
	off, err := NewServices(bg, admRes(t, "name: acme\ndns: {enabled: false}\n"), Host{}, discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := off.Reload(r2); err != nil || off.RunnerDNS("default") != nil {
		t.Fatal("no gateway: nothing resolved")
	}
}
