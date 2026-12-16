package services

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/rebind"
)

func TestSubnetOf(t *testing.T) {
	for l, want := range map[rebind.Listen]string{
		{Addr: "10.1.2.1:53", Subnet: "10.9.0.7/16"}: "10.9.0.0/16",
		{Addr: "10.1.2.1:53"}:                        "10.1.2.0/24",
		{Addr: "bogus"}:                              "invalid Prefix",
	} {
		if got := subnetOf(l).String(); got != want {
			t.Errorf("%+v: %s, want %s", l, got, want)
		}
	}
}

func TestIsHostAddr(t *testing.T) {
	addrs, err := net.InterfaceAddrs()
	if err != nil || len(addrs) == 0 {
		t.Skip("no interface addresses")
	}
	ip, _ := netip.AddrFromSlice(addrs[0].(*net.IPNet).IP)
	if !isHostAddr(ip.Unmap()) {
		t.Fatalf("%s is ours", ip)
	}
	if isHostAddr(netip.MustParseAddr("192.0.2.254")) {
		t.Fatal("TEST-NET address is not ours")
	}
}

func TestAnyForwarder(t *testing.T) {
	if AnyForwarder(dnsRes(testProfile("default", "x"))) {
		t.Fatal("no profile uses the forwarder")
	}
	if !AnyForwarder(dnsRes(testProfile("default", "x"), fwdProfile("aux", false, "strip"))) {
		t.Fatal("aux uses the forwarder")
	}
	if AnyForwarder(&config.Resolved{}) {
		t.Fatal("no profiles")
	}
}

func TestProbeDNSNoControlSocket(t *testing.T) {
	res := dnsRes()
	res.DNS.Control = t.TempDir() + "/none.sock"
	if err := ProbeDNS(context.Background(), res); err == nil || !strings.Contains(err.Error(), "control socket") {
		t.Fatalf("%v", err)
	}
}
