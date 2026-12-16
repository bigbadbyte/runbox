package regcache

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{
		512: "512 B", 2048: "2.0 KiB", 3 << 20: "3.0 MiB", 5 << 30: "5.0 GiB", 3 << 40: "3.0 TiB",
	} {
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d)=%q want %q", n, got, want)
		}
	}
	if s := DecideLimit(10<<30, 0, 0).String(); s != "limit 10.0 GiB (configured)" {
		t.Errorf("configured decision: %q", s)
	}
}

func TestStronger(t *testing.T) {
	for _, c := range []struct {
		a, b Settings
		want bool
	}{
		{Settings{Pin: true}, Settings{MaxAge: time.Hour}, true},
		{Settings{MaxAge: time.Hour}, Settings{Pin: true}, false},
		{Settings{MaxAge: 2 * time.Hour}, Settings{MaxAge: time.Hour}, true},
		{Settings{MaxAge: time.Hour}, Settings{MaxAge: time.Hour}, true},
		{Settings{MaxAge: time.Hour}, Settings{MaxAge: 2 * time.Hour}, false},
	} {
		if got := stronger(c.a, c.b); got != c.want {
			t.Errorf("stronger(%+v, %+v)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

func TestRulesForOverridesAndNil(t *testing.T) {
	var nilRules *Rules
	if s := nilRules.For("ghcr.io/x"); s.Rule != DefaultRule || !s.Cache {
		t.Fatalf("nil rules: %+v", s)
	}
	r := rules(time.Hour, Rule{Match: regexp.MustCompile(`^ghcr\.io/`), StaleMaxAge: time.Minute, UpstreamTimeout: time.Second})
	s := r.For("ghcr.io/o/app")
	if s.StaleMaxAge != time.Minute || s.UpstreamTimeout != time.Second || s.MaxAge != time.Hour || s.Rule != r.List[0].Name {
		t.Fatalf("overrides: %+v", s)
	}
	// RegistryCache.settings fills unset timeouts from Options
	g := New(Options{UpstreamTimeout: 7 * time.Second, StaleMaxAge: 3 * time.Hour, Rules: r}, NewRunners(), nil)
	if s := g.settings("docker.io/lib/x"); s.UpstreamTimeout != 7*time.Second || s.StaleMaxAge != 3*time.Hour {
		t.Fatalf("defaults from options: %+v", s)
	}
	if s := g.settings("ghcr.io/o/app"); s.UpstreamTimeout != time.Second || s.StaleMaxAge != time.Minute {
		t.Fatalf("rule wins over options: %+v", s)
	}
}

func TestRecordSweepLabeled(t *testing.T) {
	var s Stats
	r := SweepResult{Removed: 3, Freed: 300,
		ByReason: map[string]int64{ReasonTTL: 100, ReasonFull: 200}, CountByReason: map[string]int{ReasonTTL: 1, ReasonFull: 2}}
	s.RecordSweep(r, map[string]int64{"0:x": 50}, 7)
	s.RecordSweep(SweepResult{Removed: 1, Freed: 10, ByReason: map[string]int64{ReasonTTL: 10},
		CountByReason: map[string]int{ReasonTTL: 1}}, map[string]int64{"0:x": 40}, 9)
	if s.Evicted.Load() != 4 || s.EvictedBytes.Load() != 310 {
		t.Fatalf("totals %d %d", s.Evicted.Load(), s.EvictedBytes.Load())
	}
	lab, pinned := s.Labeled()
	want := map[string]int64{"evicted:ttl": 2, "evictedBytes:ttl": 110, "evicted:full": 2, "evictedBytes:full": 200, "ruleBytes:0:x": 40}
	for k, v := range want {
		if lab[k] != v {
			t.Errorf("%s=%d want %d", k, lab[k], v)
		}
	}
	if len(lab) != len(want) || pinned != 9 {
		t.Fatalf("labeled %v pinned %d", lab, pinned)
	}
}

func TestUpstreamStatus(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
	}{
		{&transport.Error{StatusCode: 403}, 403},
		{context.DeadlineExceeded, http.StatusGatewayTimeout},
		{errors.New("connection refused"), http.StatusBadGateway},
		{&transport.Error{}, http.StatusBadGateway},
	} {
		if got := upstreamStatus(c.err); got != c.want {
			t.Errorf("upstreamStatus(%v)=%d want %d", c.err, got, c.want)
		}
	}
}

func TestChildren(t *testing.T) {
	if children([]byte("not json")) != nil {
		t.Fatal("bad json: no children")
	}
	d := digestOf([]byte("x"))
	body := `{"config":{"digest":"` + d + `"},"layers":[{"digest":"bogus"}],"manifests":[{"digest":"` + d + `"}]}`
	if got := children([]byte(body)); len(got) != 2 || got[0] != d || got[1] != d {
		t.Fatalf("children %v", got)
	}
}

func TestEqualToken(t *testing.T) {
	if !equalToken(tokA, tokA) || equalToken(tokA, tokB) || equalToken(tokA, tokA[:10]) {
		t.Fatal("equalToken")
	}
}

func TestRunnersUnknownToken(t *testing.T) {
	rs := NewRunners()
	rs.pulled(tokA, "r", "x", "1")
	rs.grant(tokA, "r", "x", "d")
	if rs.hasPulled(tokA, "r", "x", "1") || rs.granted(tokA, "r", "x", "d") || rs.DeleteCreds(tokA, "r") {
		t.Fatal("unknown runner has no state")
	}
	rs.Register(tokA)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, anon := rs.waitCreds(ctx, tokA, "r", time.Minute); !anon || time.Since(start) > 10*time.Second {
		t.Fatal("cancelled context ends the wait anonymously")
	}
}

func TestServeHTTPRoutes(t *testing.T) {
	g := New(Options{Registries: []string{"docker.io"}}, NewRunners(), nil)
	for path, want := range map[string]int{"/v2/": 200, "/v2/r/" + tokA + "/docker.io/": 200, "/nope": 404, "/v2/r/x/y/z": 404} {
		w := httptest.NewRecorder()
		g.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != want {
			t.Errorf("GET %s: %d want %d", path, w.Code, want)
		}
	}
	rr, err := g.repoRef("docker.io", "library/alpine")
	if err != nil || rr.RegistryStr() != "index.docker.io" {
		t.Fatalf("docker.io maps to index.docker.io: %v %v", rr, err)
	}
	if _, err := g.repoRef("docker.io", "UPPER"); err == nil {
		t.Fatal("invalid repository accepted")
	}
}

func TestControlRejectsBadInput(t *testing.T) {
	rs := NewRunners()
	st, _ := OpenStore(t.TempDir(), nil)
	g := New(Options{}, rs, st)
	listening := false
	h := ControlWith(rs, g, st, nil, func() bool { return listening })
	for _, c := range []struct {
		method, path, body string
		want               int
	}{
		{http.MethodPut, "/runners", "not json", 400},
		{http.MethodPut, "/runners", `["short"]`, 400},
		{http.MethodPut, "/runners/" + strings.Repeat("a", 15) + "!", "", 400},
		{http.MethodPut, "/runners/" + strings.Repeat("a", 129), "", 400},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(c.method, c.path, strings.NewReader(c.body)))
		if w.Code != c.want {
			t.Errorf("%s %s %q: %d want %d", c.method, c.path, c.body, w.Code, c.want)
		}
	}
	if rs.Len() != 0 {
		t.Fatal("rejected input must not register runners")
	}
	for _, l := range []bool{false, true} {
		listening = l
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/stats", nil))
		want := `"listening":0`
		if l {
			want = `"listening":1`
		}
		if !strings.Contains(w.Body.String(), want) || !strings.Contains(w.Body.String(), `"limitBytes":0`) {
			t.Errorf("stats (listening=%v): %s", l, w.Body)
		}
	}
}

func TestControlClientErrors(t *testing.T) {
	ctx := context.Background()
	c := NewClient(filepath.Join(t.TempDir(), "none.sock"))
	if err := c.Register(ctx, tokA); err == nil {
		t.Fatal("no socket: register must fail")
	}
	if _, err := c.Stats(ctx); err == nil {
		t.Fatal("no socket: stats must fail")
	}
	if err := c.do(ctx, "BAD METHOD", "/x", nil); err == nil {
		t.Fatal("invalid request must fail")
	}
	rs := NewRunners()
	live := serveControl(t, rs)
	rs.Register(tokA)
	if err := live.Sync(ctx, nil); err != nil || rs.Len() != 0 {
		t.Fatalf("nil sync empties the set: %v %d", err, rs.Len())
	}
}

func TestListenUnixErrors(t *testing.T) {
	dir := t.TempDir()
	// a non-empty directory at the socket path cannot be removed
	busy := filepath.Join(dir, "busy")
	if err := os.MkdirAll(filepath.Join(busy, "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenUnix(busy, 0o660); err == nil {
		t.Fatal("unremovable path must fail")
	}
	if _, err := ListenUnix(filepath.Join(dir, "missing", "s.sock"), 0o660); err == nil {
		t.Fatal("missing directory must fail")
	}
	// a stale socket file is replaced
	sock := filepath.Join(dir, "s.sock")
	if err := os.WriteFile(sock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := ListenUnix(sock, 0o640)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if fi, err := os.Stat(sock); err != nil || fi.Mode().Perm() != 0o640 {
		t.Fatalf("socket mode %v %v", fi, err)
	}
}
