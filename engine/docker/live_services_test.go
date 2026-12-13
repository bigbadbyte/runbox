package docker

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/hubrun"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// liveServicesWorkflow: the service is the live image itself (httpd
// serving on :80 through its own entrypoint); the job reaches it by key.
const liveServicesWorkflow = `on: push
jobs:
  a:
    runs-on: x
    services:
      web:
        image: "${{ github.image }}"
        ports: ["80"]
        options: --health-cmd "wget -q -O /dev/null http://127.0.0.1/" --health-interval 1s --health-retries 30
    steps:
      - shell: sh
        run: |
          wget -q -O- http://web:${{ job.services.web.ports['80'] }}/ | grep -q works && echo "reached web"
          wget -q -O- http://127.0.0.1/ | grep -q works && echo "reached loopback"
`

// TestLiveHubServices runs a job with a service through run/hubrun on the
// live backend (RFC 008 slice 4): the service joins the job box's network
// and both are removed afterwards.
func TestLiveHubServices(t *testing.T) {
	agentPath := os.Getenv("SANDBOX_DOCKER_LIVE_AGENT")
	if agentPath == "" {
		t.Skip("set SANDBOX_DOCKER_LIVE_AGENT (scripts/test-docker-live.sh)")
	}
	img := envOr("SANDBOX_DOCKER_LIVE_IMAGE", "busybox:1")
	hb := liveServicesHub(t, agentPath, img)
	w, ds := spec.Parse("w.yml", []byte(liveServicesWorkflow))
	p, err := plan.New(w)
	if ds.HasErrors() || err != nil {
		t.Fatalf("%s %v", ds, err)
	}
	var mu sync.Mutex
	var logs []string
	r := hubrun.New(hubrun.Config{Hub: hb, Client: "live", Profile: "ci", Agent: "/runbox/agent", Prefix: "svc",
		File: "w.yml", Source: []byte(liveServicesWorkflow), Workdir: "/tmp/ws",
		Events: func(inst string, e agent.Event) {
			mu.Lock()
			defer mu.Unlock()
			if e.Type == agent.EvLog || e.Type == agent.EvAnnot {
				logs = append(logs, e.Text)
			}
		}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	rep := exec.Run(ctx, p, exec.Config{Runner: r, Contexts: map[string]any{"github": map[string]any{"image": img}}})
	all := strings.Join(logs, "\n")
	t.Log(all)
	if rep.Result != exec.Success || !strings.Contains(all, "reached web") || !strings.Contains(all, "reached loopback") {
		for _, j := range rep.Jobs {
			t.Logf("%s %s %v %+v", j.ID, j.Result, j.Err, j.Instances)
		}
		t.Fatal(rep.Result)
	}
	if list, _ := hb.List(context.Background(), "live"); len(list) != 0 {
		t.Fatalf("sandboxes left: %+v", list)
	}
}

func liveServicesHub(t *testing.T, agentPath, img string) *hub.Hub {
	t.Helper()
	b := liveBackend(t, t.TempDir())
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hub.New(hub.Config{
		Registry: reg,
		Profiles: map[string]hub.Profile{"ci": {Backends: []string{b.Name()}, Mode: hub.ModeExec, Max: 10 * time.Minute,
			Image:       img,
			Mounts:      []sandbox.Mount{{Source: agentPath, Target: "/runbox/agent", ReadOnly: true}},
			Overridable: hub.Overrides{Fields: map[string]hub.Bound{"image": {Allow: []string{img}}}}}},
		Clients: map[string]hub.Client{"live": {Owner: "live", Profiles: []string{"ci"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hb.Close)
	return hb
}
