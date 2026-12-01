package netsetup

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/netfw"
)

var bg = context.Background()

// nets is a fake engine network API.
type nets struct {
	n                Network
	found            bool
	inspErr, listErr error
	createErr        error
	created          []netfw.Host
}

func (f *nets) Inspect(context.Context, string) (Network, bool, error) {
	return f.n, f.found, f.inspErr
}
func (f *nets) Subnets(context.Context) ([]string, error) {
	return []string{"172.17.0.0/16"}, f.listErr
}
func (f *nets) Create(_ context.Context, h netfw.Host) error {
	f.created = append(f.created, h)
	return f.createErr
}

// ipt is a fake iptables that records commands and serves -S from what it
// was given.
type ipt struct {
	cmds   []string
	chains map[string][]string
	fail   string // a command prefix that fails
}

func (p *ipt) run(args ...string) (string, error) {
	cmd := strings.Join(args, " ")
	p.cmds = append(p.cmds, cmd)
	if p.fail != "" && strings.HasPrefix(cmd, p.fail) {
		return "", errors.New("iptables failed")
	}
	if p.chains == nil {
		p.chains = map[string][]string{}
	}
	switch args[0] {
	case "-S":
		rules, ok := p.chains[args[1]]
		if !ok {
			return "", errors.New("no chain")
		}
		return strings.Join(rules, "\n"), nil
	case "-A":
		p.chains[args[1]] = append(p.chains[args[1]], cmd)
	case "-F":
		p.chains[args[1]] = nil
	case "-D":
		return "", errors.New("not there") // jumps are never kept
	}
	return "", nil
}

func host() Host {
	return Host{
		DNS:    func(in *netfw.Inputs) { in.ResolvConf = "nameserver 192.0.2.53\n" },
		Routes: func() []string { return []string{"192.168.1.0/24"} },
		Addrs:  func() []string { return []string{"192.168.1.10"} },
	}
}

func opts(n *nets, p *ipt) Options {
	return Options{Network: "gha-ci", Nets: n, Host: host(), Run: p.run, Log: discard()}
}

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

func existing() *nets {
	return &nets{found: true, n: Network{Subnet: "10.213.0.0/24", Gateway: "10.213.0.1", Bridge: "br-gha-ci"}}
}

// An existing network is adopted and both chains are installed; a check
// afterwards passes.
func TestSetupExisting(t *testing.T) {
	n, p := existing(), &ipt{}
	o := opts(n, p)
	o.Allow = []string{"192.168.1.10:5432"}
	h, err := Setup(bg, o)
	if err != nil {
		t.Fatal(err)
	}
	if !h.Exists || len(n.created) != 0 || h.Gateway.String() != "10.213.0.1" {
		t.Fatalf("host %+v created %v", h, n.created)
	}
	fw := strings.Join(p.chains[netfw.ChainForward], "\n")
	for _, want := range []string{"-d 192.0.2.53 -p udp --dport 53 -j RETURN", "-d 192.168.1.10/32 -p tcp --dport 5432 -j RETURN",
		"-d 10.0.0.0/8 -p tcp -j REJECT"} {
		if !strings.Contains(fw, want) {
			t.Errorf("forward chain lacks %q:\n%s", want, fw)
		}
	}
	if in := strings.Join(p.chains[netfw.ChainHost], "\n"); !strings.Contains(in, "-d 192.168.1.10/32 -p tcp --dport 5432 -j RETURN") ||
		strings.Contains(in, "--dport 53") {
		t.Errorf("host chain:\n%s", in)
	}
	o.Check = true
	if _, err := Setup(bg, o); err != nil {
		t.Fatalf("check after setup: %v", err)
	}
}

// Ports opens the services' gateway ports in the host chain; its error
// stops the setup before any rule changes.
func TestSetupHostPorts(t *testing.T) {
	n, p := existing(), &ipt{}
	o := opts(n, p)
	var gotGW netip.Addr
	o.Ports = func(gw netip.Addr, _ []netfw.Allow) ([]netfw.HostPort, error) {
		gotGW = gw
		return append(netfw.TCP(5500), netfw.HostPort{Port: 53, Proto: "udp"}), nil
	}
	if _, err := Setup(bg, o); err != nil {
		t.Fatal(err)
	}
	in := strings.Join(p.chains[netfw.ChainHost], "\n")
	for _, want := range []string{"-d 10.213.0.1 -p tcp --dport 5500 -j RETURN", "-d 10.213.0.1 -p udp --dport 53 -j RETURN"} {
		if !strings.Contains(in, want) {
			t.Errorf("host chain lacks %q:\n%s", want, in)
		}
	}
	if gotGW.String() != "10.213.0.1" {
		t.Fatalf("gateway %v", gotGW)
	}
	o.Ports = func(netip.Addr, []netfw.Allow) ([]netfw.HostPort, error) {
		return nil, errors.New("dns.listen elsewhere")
	}
	p.cmds = nil
	if _, err := Setup(bg, o); err == nil || !strings.Contains(err.Error(), "dns.listen") || len(p.cmds) != 0 {
		t.Fatalf("ports error: %v, ran %v", err, p.cmds)
	}
}

// A missing network is created on a free subnet (not the used ones); a
// check never creates it.
func TestSetupCreates(t *testing.T) {
	n, p := &nets{}, &ipt{}
	o := opts(n, p)
	o.Check = true
	if _, err := Setup(bg, o); err == nil || len(n.created) != 0 {
		t.Fatalf("check created a network: %v %v", err, n.created)
	}
	o.Check = false
	h, err := Setup(bg, o)
	if err != nil {
		t.Fatal(err)
	}
	if len(n.created) != 1 || h.Exists || h.Bridge != "br-gha-ci" || !netfw.Pool.Contains(h.Subnet.Addr()) {
		t.Fatalf("created %+v", n.created)
	}
	n.createErr = errors.New("daemon says no")
	if _, err := Setup(bg, o); err == nil || !strings.Contains(err.Error(), "create network") {
		t.Fatalf("create error: %v", err)
	}
}

func TestSetupErrors(t *testing.T) {
	for name, tc := range map[string]struct {
		mod  func(*Options, *nets, *ipt)
		want string
	}{
		"no network":   {func(o *Options, _ *nets, _ *ipt) { o.Network = "" }, "runner.network is empty"},
		"inspect":      {func(_ *Options, n *nets, _ *ipt) { n.inspErr = errors.New("x") }, "inspect network"},
		"list":         {func(_ *Options, n *nets, _ *ipt) { n.listErr = errors.New("x") }, "list networks"},
		"ipv6":         {func(_ *Options, n *nets, _ *ipt) { n.n.IPv6 = true }, "IPv6"},
		"no dns":       {func(o *Options, _ *nets, _ *ipt) { o.Host.DNS = func(*netfw.Inputs) {} }, "DNS"},
		"bad allow":    {func(o *Options, _ *nets, _ *ipt) { o.Allow = []string{"10.213.0.5"} }, "overlaps"},
		"apply":        {func(_ *Options, _ *nets, p *ipt) { p.fail = "-F" }, "firewall"},
		"check absent": {func(o *Options, _ *nets, _ *ipt) { o.Check = true }, "firewall: chain"},
	} {
		t.Run(name, func(t *testing.T) {
			n, p := existing(), &ipt{}
			o := opts(n, p)
			tc.mod(&o, n, p)
			if _, err := Setup(bg, o); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRealHost(t *testing.T) {
	if RealHost.DNS == nil || RealHost.Routes == nil || RealHost.Addrs == nil {
		t.Fatal("RealHost incomplete")
	}
}
