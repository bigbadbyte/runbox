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

const liveWorkflow = `on: push
jobs:
  gen:
    runs-on: x
    outputs: {v: "${{ steps.s.outputs.v }}"}
    strategy: {matrix: {n: [1, 2]}}
    steps:
      - id: s
        shell: sh
        run: |
          echo "in box: $(id -u) ${{ secrets.T }}"
          echo "v=${{ matrix.n }}" >> "$GITHUB_OUTPUT"
  use:
    runs-on: x
    needs: gen
    steps:
      - shell: sh
        run: test "${{ needs.gen.outputs.v }}" = 2 && test ! -e /var/lib/gha-scaleset && echo ok
`

// liveHub is a hub on the live backend whose "ci" profile mounts the agent.
func liveHub(t *testing.T, agentPath string) *hub.Hub {
	t.Helper()
	b := liveBackend(t, t.TempDir())
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hub.New(hub.Config{
		Registry: reg,
		Profiles: map[string]hub.Profile{"ci": {Backends: []string{b.Name()}, Mode: hub.ModeExec, Max: 10 * time.Minute,
			Mounts: []sandbox.Mount{{Source: agentPath, Target: "/runbox/agent", ReadOnly: true}}}},
		Clients: map[string]hub.Client{"live": {Owner: "live", Profiles: []string{"ci"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hb.Close)
	return hb
}

// TestLiveHubRun runs a workflow through run/hubrun on a real hub and the
// live backend: the agent binary (SANDBOX_DOCKER_LIVE_AGENT, a host path the
// daemon can mount) runs the steps in throwaway sandbox-live-* containers.
func TestLiveHubRun(t *testing.T) {
	agentPath := os.Getenv("SANDBOX_DOCKER_LIVE_AGENT")
	if agentPath == "" {
		t.Skip("set SANDBOX_DOCKER_LIVE_AGENT (scripts/test-docker-live.sh)")
	}
	hb := liveHub(t, agentPath)
	w, ds := spec.Parse("w.yml", []byte(liveWorkflow))
	p, err := plan.New(w)
	if ds.HasErrors() || err != nil {
		t.Fatalf("%s %v", ds, err)
	}
	var mu sync.Mutex
	var logs []string
	r := hubrun.New(hubrun.Config{Hub: hb, Client: "live", Profile: "ci", Agent: "/runbox/agent", Prefix: "hubrun",
		File: "w.yml", Source: []byte(liveWorkflow), Secrets: map[string]string{"T": "sekrit"}, Workdir: "/tmp/ws",
		Events: func(inst string, e agent.Event) {
			mu.Lock()
			defer mu.Unlock()
			if e.Type == agent.EvLog || e.Type == agent.EvAnnot {
				logs = append(logs, inst+": "+e.Text)
			}
		}})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	rep := exec.Run(ctx, p, exec.Config{Runner: r})
	all := strings.Join(logs, "\n")
	t.Log(all)
	if rep.Result != exec.Success || !strings.Contains(all, "use: ok") || strings.Contains(all, "sekrit") ||
		!strings.Contains(all, "***") {
		for _, j := range rep.Jobs {
			t.Logf("%s %s %v %+v", j.ID, j.Result, j.Err, j.Instances)
		}
		t.Fatal(rep.Result)
	}
	if list, _ := hb.List(context.Background(), "live"); len(list) != 0 {
		t.Fatalf("sandboxes left: %+v", list)
	}
}
