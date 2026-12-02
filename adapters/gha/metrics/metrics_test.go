package metrics

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

func scrape(t *testing.T, h http.Handler, path string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	b, _ := io.ReadAll(rec.Body)
	return rec.Code, string(b)
}

func TestSeries(t *testing.T) {
	r := New("1.2.3", ID{Profile: "gha", ScaleSet: "acme", Driver: "github"})
	r.RunnerStarted()
	r.RunnerStartFailed()
	r.AdmissionOverdue()
	r.RunnerRemoved(scaler.ReasonJobCompleted)
	r.RunnerRemoveFailed()
	r.JobStarted()
	r.JobCompleted("success", 90*time.Second)
	r.JobCompleted("", 0)
	r.VolumeAttach("repo", true)
	r.VolumeAttach("workflow", false)
	r.VolumeAttachTime("repo", scaler.PhaseMount, time.Second)
	r.EarlyAttach(scaler.EarlyConfirmed)
	if _, body := scrape(t, r.Handler(), "/metrics"); strings.Contains(body, "advertised_capacity{") {
		t.Error("advertised_capacity present before advertising")
	}
	if _, body := scrape(t, r.Handler(), "/metrics"); strings.Contains(body, "dns_firewall_ok") {
		t.Error("dns_firewall_ok present before a check")
	}
	r.SetDNSFirewallOK(false)
	r.SetDNSFirewallOK(true)
	r.Observe(scaler.Stats{Desired: 3, Idle: 1, Busy: 2, Pending: 1, Min: 1, Max: 4, Advertised: 2, Online: true})
	code, body := scrape(t, r.Handler(), "/metrics")
	if code != 200 {
		t.Fatalf("code %d", code)
	}
	l := `profile="gha",scale_set="acme"`
	for _, want := range []string{
		`gha_scaleset_build_info{version="1.2.3"} 1`,
		`gha_scaleset_runners_started_total{driver="github",` + l + `} 1`,
		`gha_scaleset_runner_start_failures_total{driver="github",` + l + `} 1`,
		`gha_scaleset_admission_overdue_total{driver="github",` + l + `} 1`,
		`gha_scaleset_runners_removed_total{driver="github",profile="gha",reason="job_completed",scale_set="acme"} 1`,
		`gha_scaleset_runner_remove_failures_total{driver="github",` + l + `} 1`,
		`gha_scaleset_jobs_started_total{driver="github",` + l + `} 1`,
		`gha_scaleset_jobs_completed_total{driver="github",profile="gha",result="success",scale_set="acme"} 1`,
		`gha_scaleset_jobs_completed_total{driver="github",profile="gha",result="unknown",scale_set="acme"} 1`,
		`gha_scaleset_job_duration_seconds_count{driver="github",` + l + `} 1`,
		`gha_scaleset_desired_runners{driver="github",` + l + `} 3`,
		`gha_scaleset_runners{driver="github",` + l + `,state="busy"} 2`,
		`gha_scaleset_runners_pending_removal{driver="github",` + l + `} 1`,
		`gha_scaleset_listener_up{driver="github",` + l + `} 1`,
		`gha_scaleset_advertised_capacity{driver="github",` + l + `} 2`,
		"gha_scaleset_dns_firewall_ok 1",
		`gha_scaleset_volume_attach_total{driver="github",kind="repo",profile="gha",result="ok",scale_set="acme"} 1`,
		`gha_scaleset_volume_attach_total{driver="github",kind="workflow",profile="gha",result="error",scale_set="acme"} 1`,
		`gha_scaleset_volume_attach_seconds_count{driver="github",kind="repo",phase="mount",` + l + `} 1`,
		`gha_scaleset_volume_early_attach_total{driver="github",profile="gha",result="confirmed",scale_set="acme"} 1`,
		`go_goroutines`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s", want)
		}
	}
	r.Observe(scaler.Stats{})
	if _, body := scrape(t, r.Handler(), "/metrics"); !strings.Contains(body, `gha_scaleset_listener_up{driver="github",`+l+`} 0`) {
		t.Error("listener_up not 0")
	}
}

func TestHealth(t *testing.T) {
	r := New("dev", ID{})
	h := r.Handler()
	if code, _ := scrape(t, h, "/healthz"); code != 200 {
		t.Fatalf("healthz %d", code)
	}
	if code, _ := scrape(t, h, "/readyz"); code != 503 {
		t.Fatalf("readyz before ready %d", code)
	}
	r.SetReady()
	if code, _ := scrape(t, h, "/readyz"); code != 200 {
		t.Fatalf("readyz %d", code)
	}
}

// Profiles share one registry; /readyz waits for all of them.
func TestRegistryProfiles(t *testing.T) {
	g := NewRegistry("dev")
	a := g.Profile(ID{Profile: "root", ScaleSet: "a", Driver: "github"})
	b := g.Profile(ID{Profile: "x", ScaleSet: "b", Driver: "github"})
	if a.Registry() != g {
		t.Fatal("registry")
	}
	a.RunnerStarted()
	b.RunnerStarted()
	b.RunnerStarted()
	h := g.Handler()
	_, body := scrape(t, h, "/metrics")
	for _, w := range []string{`gha_scaleset_runners_started_total{driver="github",profile="root",scale_set="a"} 1`,
		`gha_scaleset_runners_started_total{driver="github",profile="x",scale_set="b"} 2`} {
		if !strings.Contains(body, w) {
			t.Errorf("missing %s", w)
		}
	}
	a.SetReady()
	if code, _ := scrape(t, h, "/readyz"); code != 503 {
		t.Fatalf("readyz with one profile not ready: %d", code)
	}
	g.Forget(b)
	g.Forget(b)
	if code, _ := scrape(t, h, "/readyz"); code != 200 {
		t.Fatalf("readyz after forget: %d", code)
	}
	if NewRegistry("dev").Ready() {
		t.Fatal("ready without profiles")
	}
}

func TestServe(t *testing.T) {
	r := New("dev", ID{Profile: RootProfile})
	log := slog.New(slog.DiscardHandler)
	ctx, cancel := context.WithCancel(context.Background())
	addr, err := r.Serve(ctx, "127.0.0.1:0", log)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get("http://" + addr + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz %v %v", resp, err)
	}
	_ = resp.Body.Close()
	if _, err := r.Serve(ctx, addr, log); err == nil {
		t.Fatal("second listen on the same address succeeded")
	}
	cancel()
	for range 200 {
		if _, err := http.Get("http://" + addr + "/healthz"); err != nil {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("server still up after cancel")
}
