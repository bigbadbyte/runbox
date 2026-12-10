package hostsvc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var bg = context.Background()

// call is one request the fake service saw.
type call struct{ method, path, body string }

// service is a fake control socket; status answers every request.
type service struct {
	mu     sync.Mutex
	calls  []call
	status int
	reply  string // body of a 2xx answer (status 200 then)
}

func (s *service) seen() []call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]call(nil), s.calls...)
}

// serve starts s on a fresh unix socket (short path: sun_path is 108 bytes).
func serve(t *testing.T, s *service) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "hs")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "c.sock")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.calls = append(s.calls, call{r.Method, r.URL.Path, string(b)})
		st, reply := s.status, s.reply
		s.mu.Unlock()
		switch {
		case st == 0 && reply != "":
			st = http.StatusOK
		case st == 0:
			st = http.StatusNoContent
		}
		w.WriteHeader(st)
		if st >= 300 {
			_, _ = w.Write([]byte("nope\n"))
		} else if reply != "" {
			_, _ = w.Write([]byte(reply))
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	return path
}

func TestCacheClient(t *testing.T) {
	s := &service{}
	c := NewCacheClient(serve(t, s))
	if err := errors.Join(c.Register(bg, "tok"), c.Unregister(bg, "tok"), c.Sync(bg, nil), c.Sync(bg, []string{"a"})); err != nil {
		t.Fatal(err)
	}
	want := []call{{"PUT", "/runners/tok", ""}, {"DELETE", "/runners/tok", ""}, {"PUT", "/runners", "[]"}, {"PUT", "/runners", `["a"]`}}
	if got := s.seen(); len(got) != len(want) {
		t.Fatalf("calls %v", got)
	}
	for i, c := range s.seen() {
		if c.method != want[i].method || c.path != want[i].path || strings.TrimSpace(c.body) != want[i].body {
			t.Errorf("call %d: %+v want %+v", i, c, want[i])
		}
	}
	s.status = http.StatusBadRequest
	if err := c.Register(bg, "tok"); err == nil || !strings.Contains(err.Error(), "registry cache PUT /runners/tok: 400 nope") {
		t.Fatalf("status error: %v", err)
	}
	if err := NewCacheClient("/nonexistent/x.sock").Register(bg, "t"); err == nil {
		t.Fatal("no socket: want error")
	}
	if err := c.s.do(bg, "BAD METHOD", "/", nil); err == nil {
		t.Fatal("bad request: want error")
	}
}

func TestDNSControl(t *testing.T) {
	s := &service{}
	c := NewDNSControl(serve(t, s))
	ip := netip.MustParseAddr("10.213.0.7")
	cl := DNSClient{Profile: "root", ScaleSet: "acme", Driver: "github", AAAA: "strip"}
	if err := errors.Join(c.Register(bg, ip, cl), c.Unregister(bg, ip), c.Sync(bg, map[netip.Addr]DNSClient{ip: cl})); err != nil {
		t.Fatal(err)
	}
	got := s.seen()
	if len(got) != 3 || got[0].path != "/clients/10.213.0.7" || got[1].method != "DELETE" || got[2].path != "/clients" {
		t.Fatalf("calls %+v", got)
	}
	var m map[string]DNSClient
	if err := json.Unmarshal([]byte(got[2].body), &m); err != nil || m["10.213.0.7"] != cl {
		t.Fatalf("sync body %q: %v", got[2].body, err)
	}
}

func TestAnnounce(t *testing.T) {
	a, b := &service{}, &service{status: http.StatusConflict}
	pa, pb := serve(t, a), serve(t, b)
	errs := AnnounceAll(bg, map[string]Listen{pa: {Addr: "10.213.0.1:53", Subnet: "10.213.0.0/24"}, pb: {Addr: "10.213.0.1:5500"}})
	if len(errs) != 1 || errs[pb] == nil || !strings.Contains(errs[pb].Error(), "10.213.0.1:5500") {
		t.Fatalf("errs %v", errs)
	}
	if got := a.seen(); len(got) != 1 || got[0].path != "/listen" || !strings.Contains(got[0].body, `"subnet":"10.213.0.0/24"`) {
		t.Fatalf("announce %+v", got)
	}
}

func TestCacheHelpers(t *testing.T) {
	for in, want := range map[string]string{"https://Index.Docker.io/v2/": "docker.io", "registry-1.docker.io": "docker.io",
		"http://ghcr.io/x": "ghcr.io", "Reg.local:5000": "reg.local:5000"} {
		if got := NormRegistry(in); got != want {
			t.Errorf("%s: %s want %s", in, got, want)
		}
	}
	env := CacheEnv("http://10.213.0.1:5500", "tok", []string{"docker.io", "ghcr.io"})
	if env[EnvCacheRegistries] != "docker.io,ghcr.io" || env["GHA_GATEWAY_TOKEN"] != "tok" || len(env) != 6 {
		t.Fatalf("env %v", env)
	}
	if CacheEnv("u", "", []string{"x"}) != nil || CacheEnv("u", "t", nil) != nil || CacheEnv("", "t", []string{"x"}) != nil {
		t.Fatal("partial env")
	}
	a, b := NewToken(), NewToken()
	if raw, err := base64.RawURLEncoding.DecodeString(a); err != nil || len(raw) != 32 || a == b {
		t.Fatalf("tokens %q %q %v", a, b, err)
	}
}

// Loop calls Down once when fn starts failing and Up once when it works
// again; a kick runs it early.
func TestLoop(t *testing.T) {
	var n, downs, ups atomic.Int64
	ctx, cancel := context.WithCancel(bg)
	kick := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		Loop{Every: time.Hour, Kick: kick, Down: func(error) { downs.Add(1) }, Up: func() { ups.Add(1) }}.Run(ctx, func(context.Context) error {
			if k := n.Add(1); k == 2 || k == 3 {
				return errors.New("down")
			}
			return nil
		})
	}()
	for range 4 {
		kick <- struct{}{}
	}
	cancel()
	<-done
	if n.Load() != 5 || downs.Load() != 1 || ups.Load() != 1 {
		t.Fatalf("runs %d downs %d ups %d", n.Load(), downs.Load(), ups.Load())
	}
	ctx, cancel = context.WithCancel(bg)
	var m atomic.Int64
	go func() {
		for m.Load() < 3 {
			time.Sleep(time.Millisecond)
		}
		cancel()
	}()
	Loop{Every: time.Millisecond}.Run(ctx, func(context.Context) error { m.Add(1); return errors.New("x") })
}

type syncer struct {
	mu   sync.Mutex
	sets []map[netip.Addr]DNSClient
	err  error
}

func (s *syncer) Sync(_ context.Context, all map[netip.Addr]DNSClient) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sets = append(s.sets, all)
	return s.err
}

func (s *syncer) last() (int, map[netip.Addr]DNSClient) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sets) == 0 {
		return 0, nil
	}
	return len(s.sets), s.sets[len(s.sets)-1]
}

// The link registers every runner with a known address, looks each one up
// once, and skips one whose address isn't readable yet.
func TestDNSLink(t *testing.T) {
	sy := &syncer{}
	var lookups atomic.Int64
	ids := map[string]DNSClient{"a": {ScaleSet: "acme"}, "bad": {ScaleSet: "acme"}}
	l := &DNSLink{C: sy, Log: slog.New(slog.DiscardHandler),
		Runners: func(context.Context) (map[string]DNSClient, error) { return ids, nil },
		Addr: func(_ context.Context, id string) (netip.Addr, error) {
			lookups.Add(1)
			if id == "bad" {
				return netip.Addr{}, errors.New("no ip")
			}
			return netip.MustParseAddr("10.213.0.9"), nil
		},
	}
	for range 2 {
		if err := l.SyncOnce(bg); err != nil {
			t.Fatal(err)
		}
	}
	if _, m := sy.last(); len(m) != 1 || m[netip.MustParseAddr("10.213.0.9")].ScaleSet != "acme" || lookups.Load() != 3 {
		t.Fatalf("set %v lookups %d", m, lookups.Load())
	}
	l.Runners = func(context.Context) (map[string]DNSClient, error) { return nil, errors.New("hub") }
	if err := l.SyncOnce(bg); err == nil {
		t.Fatal("ids error")
	}
}

// Run syncs at start and on Kick; Kick never blocks; outages are logged
// once each way.
func TestDNSLinkRun(t *testing.T) {
	sy := &syncer{err: errors.New("down")}
	l := &DNSLink{C: sy, Log: slog.New(slog.DiscardHandler),
		Runners: func(context.Context) (map[string]DNSClient, error) { return nil, nil },
		Addr:    func(context.Context, string) (netip.Addr, error) { return netip.Addr{}, nil },
	}
	l.Kick()
	l.Kick()
	ctx, cancel := context.WithCancel(bg)
	done := make(chan struct{})
	go func() { l.Run(ctx); close(done) }()
	waitSyncs(t, sy, 2)
	sy.mu.Lock()
	sy.err = nil
	sy.mu.Unlock()
	l.Kick()
	waitSyncs(t, sy, 3)
	cancel()
	<-done
}

func waitSyncs(t *testing.T, sy *syncer, n int) {
	t.Helper()
	for range 400 {
		if k, _ := sy.last(); k >= n {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("fewer than %d syncs", n)
}
