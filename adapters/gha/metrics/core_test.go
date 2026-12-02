package metrics

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"

	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

var coreID = ID{Profile: "root", ScaleSet: "ci", Driver: "github"}

const coreL = `driver="github",profile="root",scale_set="ci"`

// scrapeAs fetches /metrics with an Accept header.
func scrapeAs(t *testing.T, h http.Handler, accept string) (string, string) {
	t.Helper()
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/metrics", nil)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.Header.Get("Content-Type"), string(b)
}

const acceptOM = "application/openmetrics-text;version=1.0.0,text/plain;version=0.0.4;q=0.5"

func wantAll(t *testing.T, body string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(body, w) {
			t.Errorf("missing %s", w)
		}
	}
}

func TestJobSeries(t *testing.T) {
	r := New("1", coreID)
	run := scaler.Run{WorkflowRunID: "1001", Runner: "r-1", Event: "push"}
	r.JobsAcquired(2)
	r.JobTimes(30*time.Second, 4*time.Second, run)
	r.JobTimes(0, 0, run)
	r.JobCompleted("", 0)
	r.JobCompletedRun("success", 90*time.Second, run)
	r.Prep(map[string]time.Duration{"register": time.Second, "dockerd": 3 * time.Second}, 9*time.Second, run)
	r.Prep(nil, 0, run)
	_, body := scrape(t, r.Handler(), "/metrics")
	wantAll(t, body,
		`gha_scaleset_jobs_acquired_total{`+coreL+`} 2`,
		`gha_scaleset_runner_startup_seconds_count{`+coreL+`} 1`,
		`gha_scaleset_job_queue_seconds_count{`+coreL+`} 1`,
		`gha_scaleset_job_duration_seconds_count{`+coreL+`} 1`,
		`gha_scaleset_jobs_completed_total{driver="github",profile="root",result="unknown",scale_set="ci"} 1`,
		`gha_scaleset_jobs_completed_total{driver="github",profile="root",result="success",scale_set="ci"} 1`,
		`gha_scaleset_runner_prep_phase_seconds_count{driver="github",phase="dockerd",profile="root",scale_set="ci"} 1`,
		`gha_scaleset_runner_prep_seconds_count{`+coreL+`} 1`)
}

func TestAdmissionSeries(t *testing.T) {
	g := NewRegistry("1")
	r := g.Profile(coreID)
	r.AdmissionDeferred("cpus")
	r.AdmissionDeferred("cpus")
	r.CapDeferred()
	r.AdmissionWait(42 * time.Second)
	g.SetHostCapacity(Capacity{CPUs: 8, MemoryMB: 1024, DiskMB: 2}, Capacity{CPUs: 2})
	_, body := scrape(t, g.Handler(), "/metrics")
	wantAll(t, body,
		`gha_scaleset_admission_deferred_total{driver="github",profile="root",resource="cpus",scale_set="ci"} 2`,
		`gha_scaleset_global_cap_deferrals_total{`+coreL+`} 1`,
		`gha_scaleset_admission_wait_seconds_sum{`+coreL+`} 42`,
		`gha_scaleset_host_allocatable{resource="cpus"} 8`,
		`gha_scaleset_host_allocatable{resource="memory"} 1.073741824e+09`,
		`gha_scaleset_host_allocatable{resource="disk"} 2.097152e+06`,
		`gha_scaleset_host_booked{resource="cpus"} 2`)
}

// queue_length shows only the current reason; runner_image_info drops
// images no runner uses, per profile; runtime_info keeps one value.
func TestStateSeries(t *testing.T) {
	g := NewRegistry("1")
	r := g.Profile(coreID)
	other := g.Profile(ID{Profile: "x", ScaleSet: "x", Driver: "github"})
	old, cur := scaler.RunnerImage{Ref: "x:0.21.0", Version: "0.21.0"}, scaler.RunnerImage{Ref: "x:0.21.1", Version: "0.21.1"}
	other.Observe(scaler.Stats{Images: []scaler.RunnerImage{cur}})
	r.Observe(scaler.Stats{Queue: 3, QueueReason: "memory", Images: []scaler.RunnerImage{old, cur, cur}})
	r.Runtime("runc", "none")
	r.Runtime("sysbox-runc", "userns")
	r.Restarted()
	_, body := scrape(t, g.Handler(), "/metrics")
	wantAll(t, body,
		`gha_scaleset_queue_length{driver="github",profile="root",reason="memory",scale_set="ci"} 3`,
		`gha_scaleset_queue_length{driver="github",profile="root",reason="slots",scale_set="ci"} 0`,
		`gha_scaleset_runner_image_info{driver="github",image="x:0.21.0",profile="root",scale_set="ci",version="0.21.0"} 1`,
		`gha_scaleset_runner_image_info{driver="github",image="x:0.21.1",profile="root",scale_set="ci",version="0.21.1"} 2`,
		`gha_scaleset_runner_image_info{driver="github",image="x:0.21.1",profile="x",scale_set="x",version="0.21.1"} 1`,
		`gha_scaleset_runtime_info{confinement="userns",driver="github",profile="root",runtime="sysbox-runc",scale_set="ci"} 1`,
		`gha_scaleset_profile_restarts_total{`+coreL+`} 1`)
	if strings.Contains(body, `runtime="runc"`) {
		t.Error("old runtime_info kept")
	}
	r.Observe(scaler.Stats{Images: []scaler.RunnerImage{cur}})
	_, body = scrape(t, g.Handler(), "/metrics")
	if strings.Contains(body, `image="x:0.21.0"`) || !strings.Contains(body, `profile="x",scale_set="x",version="0.21.1"} 1`) {
		t.Error("a gone image must drop out, only for its profile")
	}
	wantAll(t, body, `gha_scaleset_queue_length{driver="github",profile="root",reason="memory",scale_set="ci"} 0`)
}

func TestExemplars(t *testing.T) {
	r := New("1", coreID)
	r.JobCompletedRun("success", 90*time.Second, scaler.Run{WorkflowRunID: "1001", Runner: "r-1001", Event: "push"})
	ct, out := scrapeAs(t, r.Handler(), acceptOM)
	if !strings.HasPrefix(ct, "application/openmetrics-text") {
		t.Fatalf("content type %q", ct)
	}
	var hit string
	for _, l := range strings.Split(out, "\n") {
		if strings.HasPrefix(l, "gha_scaleset_job_duration_seconds_bucket{") && strings.Contains(l, " # {") {
			hit = l
		}
	}
	for _, want := range []string{`workflow_run_id="1001"`, `runner="r-1001"`, `event="push"`, `} 90.0 `} {
		if !strings.Contains(hit, want) {
			t.Errorf("exemplar %q lacks %s", hit, want)
		}
	}
	ct, txt := scrapeAs(t, r.Handler(), "")
	if !strings.HasPrefix(ct, "text/plain") || strings.Contains(txt, "# {") {
		t.Errorf("text format changed: %q", ct)
	}
}

func TestExemplarsOff(t *testing.T) {
	r := NewRegistry("1", Options{}).Profile(coreID)
	r.JobCompletedRun("success", 90*time.Second, scaler.Run{WorkflowRunID: "1001"})
	ct, out := scrapeAs(t, r.Handler(), acceptOM)
	if !strings.HasPrefix(ct, "text/plain") || strings.Contains(out, "# {") {
		t.Errorf("exemplars off must serve plain text without exemplars: %q", ct)
	}
}

func TestExemplarLabelLimit(t *testing.T) {
	o := Options{Exemplars: true}
	l := o.exemplar(scaler.Run{WorkflowRunID: "21667643306", Runner: strings.Repeat("r", 90), Event: "pull_request"})
	if l["workflow_run_id"] != "21667643306" || l["event"] != "" {
		t.Errorf("want event dropped first, got %v", l)
	}
	if o.exemplar(scaler.Run{Runner: "x"}) != nil {
		t.Error("exemplar without a run id")
	}
	if o.exemplar(scaler.Run{WorkflowRunID: strings.Repeat("9", 200)}) != nil {
		t.Error("no label set fits: none")
	}
}

// Native histograms: gathered with a native part when on; the classic
// buckets always stay.
func TestNativeHistograms(t *testing.T) {
	for _, on := range []bool{false, true} {
		g := NewRegistry("1", Options{NativeHistograms: on})
		g.Profile(coreID).JobCompleted("success", 90*time.Second)
		mfs, err := g.reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		h := histOf(mfs, "gha_scaleset_job_duration_seconds")
		if h == nil || (h.Schema != nil) != on || len(h.Bucket) == 0 {
			t.Errorf("native=%v: %+v", on, h)
		}
	}
}

func histOf(mfs []*dto.MetricFamily, name string) *dto.Histogram {
	for _, mf := range mfs {
		if mf.GetName() == name && len(mf.Metric) > 0 {
			return mf.Metric[0].Histogram
		}
	}
	return nil
}
