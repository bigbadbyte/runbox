package services

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/dnsfwd"
	"golang.org/x/net/dns/dnsmessage"
)

func discard() *slog.Logger { return slog.New(slog.DiscardHandler) }

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *syncBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

// testProfile: a root-free profile with the given id and scale set name.
func testProfile(id, name string) config.Profile {
	c := config.Default()
	c.Name, c.Driver = name, "testfake"
	c.Run.Image, c.Run.Runtime, c.Run.Network = "img:1", "sysbox-runc", "gha-ci"
	return config.Profile{ID: id, Config: c}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func dnsRes(profiles ...config.Profile) *config.Resolved {
	res := &config.Resolved{Profiles: profiles}
	res.DNS = config.DNSConfig{Enabled: true, Listen: "10.213.0.1:53", Control: "/run/gha-dns/control.sock",
		Upstreams: []string{"host"}, Timeout: config.Duration{Duration: time.Second}, Attempts: 3,
		CheckInterval: config.Duration{Duration: time.Minute}}
	return res
}

func fwdProfile(id string, fallback bool, aaaa string) config.Profile {
	p := testProfile(id, id+"-ci")
	p.Config.Run.DNS = config.RunnerDNS{Use: "forwarder", Fallback: fallback, AAAA: aaaa}
	return p
}

// End to end on loopback: the forwarder service answers, -check's probe
// passes, the control socket works, dns-config prints values.
func TestServeDNSAndProbe(t *testing.T) {
	up := fakeUpstream(t)
	old := hostDNSOf
	hostDNSOf = func() []netip.Addr { return nil }
	t.Cleanup(func() { hostDNSOf = old })
	port := freeUDPPort(t)
	res := dnsRes(fwdProfile(config.DefaultProfile, true, "onlyIfNoA"))
	res.DNS.Listen = "127.0.0.1:" + port
	res.DNS.Control = filepath.Join(t.TempDir(), "dns.sock")
	upstreamOverride = dnsfwd.FixedServers(up)
	t.Cleanup(func() { upstreamOverride = nil })
	res.DNS.Cache = config.DNSCacheConfig{MaxEntries: 100, MaxTTL: config.Duration{Duration: time.Hour}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- ServeDNS(ctx, res, discard()) }()
	waitProbe(t, res)
	s, err := dnsfwd.NewControlClient(res.DNS.Control).Stats(context.Background())
	if err != nil || !s.Up || len(s.Profiles) != 1 || s.Profiles[0].Profile != "root" {
		t.Fatalf("stats %+v %v", s, err)
	}
	checkDNSValues(t, res, port)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	res.DNS.Enabled = false
	if ServeDNS(context.Background(), res, discard()) == nil {
		t.Fatal("disabled: error")
	}
}

// waitProbe: ProbeDNS succeeds within 2s.
func waitProbe(t *testing.T, res *config.Resolved) {
	t.Helper()
	var err error
	for i := 0; i < 100; i++ {
		if err = ProbeDNS(context.Background(), res); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("probe: %v", err)
}

func checkDNSValues(t *testing.T, res *config.Resolved, port string) {
	t.Helper()
	for k, want := range map[string]string{"dns.enabled": "true", "dns.listen": res.DNS.Listen, "dns.port": port, "dns.control": res.DNS.Control} {
		if v, err := DNSValue(res, k); err != nil || v != want {
			t.Errorf("%s = %q %v", k, v, err)
		}
	}
	if _, err := DNSValue(res, "dns.nope"); err == nil {
		t.Error("unknown key")
	}
}

func freeUDPPort(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	l, err := net.Listen("tcp4", pc.LocalAddr().String())
	if err != nil {
		t.Skip("port not free for tcp too")
	}
	l.Close()
	_, p, _ := net.SplitHostPort(pc.LocalAddr().String())
	return p
}

// fakeUpstream answers A github.com. with 192.0.2.1 on loopback UDP.
func fakeUpstream(t *testing.T) string {
	t.Helper()
	pc, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pc.Close() })
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			if out := answerA(buf[:n]); out != nil {
				_, _ = pc.WriteTo(out, addr)
			}
		}
	}()
	return pc.LocalAddr().String()
}

// answerA answers any A query with 192.0.2.1 (TTL 60), others NODATA.
func answerA(b []byte) []byte {
	var m dnsmessage.Message
	if m.Unpack(b) != nil || len(m.Questions) != 1 {
		return nil
	}
	q := m.Questions[0]
	r := dnsmessage.Message{Header: dnsmessage.Header{ID: m.Header.ID, Response: true, RecursionAvailable: true}, Questions: m.Questions}
	if q.Type == dnsmessage.TypeA {
		r.Answers = []dnsmessage.Resource{{Header: dnsmessage.ResourceHeader{Name: q.Name, Type: q.Type, Class: q.Class, TTL: 60},
			Body: &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}}}}
	}
	out, _ := r.Pack()
	return out
}
