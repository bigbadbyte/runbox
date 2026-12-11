package docker

import (
	"context"
	"fmt"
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

// liveActionsWorkflow is RFC 006's end to end: the real actions/checkout@v4
// (native and, with -native=false, the action itself), actions/setup-go@v5
// and a composite action, fetched from github.com inside the box. The real
// checkout needs a token (GitHub always gives one): without
// SANDBOX_DOCKER_LIVE_GITHUB_TOKEN the -native=false pass skips checkout.
const liveActionsWorkflow = `on: push
jobs:
  a:
    runs-on: x
    outputs: {said: "${{ steps.h.outputs.said }}"}
    steps:
      - {if: "vars.checkout == 'true'", uses: actions/checkout@v4, with: {repository: actions/checkout, ref: v4, path: co}}
      - {uses: actions/setup-go@v5, with: {go-version: "1.22.5", cache: false}}
      - shell: sh
        run: |
          mkdir -p .acts/hello; d='$'
          printf '%s\n' "outputs: {said: {value: \"${d}{{ steps.s.outputs.said }}\"}}" 'runs:' '  using: composite' '  steps:' \
            '    - {id: s, shell: sh, run: echo "said=$(go version | cut -d" " -f3)" >> "$GITHUB_OUTPUT"}' > .acts/hello/action.yml
      - {id: h, uses: ./.acts/hello}
      - shell: sh
        run: |
          test -f co/action.yml || test "${{ vars.checkout }}" != true
          test "${{ steps.h.outputs.said }}" = go1.22.5 && echo actions-ok
`

// TestLiveHubActions runs liveActionsWorkflow through run/hubrun on the live
// backend: boxes of SANDBOX_DOCKER_LIVE_ACTIONS_IMAGE (git and Node at
// SANDBOX_DOCKER_LIVE_NODE) on the engine network SANDBOX_DOCKER_LIVE_NETWORK.
func TestLiveHubActions(t *testing.T) {
	agentPath, image := os.Getenv("SANDBOX_DOCKER_LIVE_AGENT"), os.Getenv("SANDBOX_DOCKER_LIVE_ACTIONS_IMAGE")
	if agentPath == "" || image == "" {
		t.Skip("set SANDBOX_DOCKER_LIVE_AGENT and SANDBOX_DOCKER_LIVE_ACTIONS_IMAGE (scripts/test-docker-live.sh runc TestLiveHubActions)")
	}
	for _, native := range []bool{true, false} {
		hb := liveActionsHub(t, agentPath, image)
		w, ds := spec.Parse("w.yml", []byte(liveActionsWorkflow))
		p, err := plan.New(w)
		if ds.HasErrors() || err != nil {
			t.Fatalf("%s %v", ds, err)
		}
		var mu sync.Mutex
		var logs []string
		token := os.Getenv("SANDBOX_DOCKER_LIVE_GITHUB_TOKEN")
		checkout := fmt.Sprint(native || token != "")
		r := hubrun.New(hubrun.Config{Hub: hb, Client: "live", Profile: "ci", Agent: "/runbox/agent", Prefix: "actions",
			File: "w.yml", Source: []byte(liveActionsWorkflow), Workdir: "/tmp/ws", NoNative: !native,
			Secrets:  map[string]string{"GITHUB_TOKEN": token},
			AgentEnv: map[string]string{agent.EnvNode: os.Getenv("SANDBOX_DOCKER_LIVE_NODE"), "TMPDIR": "/tmp"},
			Events: func(inst string, e agent.Event) {
				mu.Lock()
				defer mu.Unlock()
				logs = append(logs, inst+": "+e.Text)
			}})
		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
		gh := map[string]any{"repository": "actions/checkout", "event_name": "push", "server_url": "https://github.com"}
		rep := exec.Run(ctx, p, exec.Config{Runner: r, Contexts: map[string]any{"github": gh, "vars": map[string]any{"checkout": checkout}}})
		cancel()
		all := strings.Join(logs, "\n")
		t.Logf("native=%v\n%s", native, all)
		if rep.Result != exec.Success || !strings.Contains(all, "actions-ok") || strings.Contains(all, "runs natively") != native {
			t.Fatalf("native=%v: %s %+v", native, rep.Result, rep.Job("a"))
		}
	}
}

func liveActionsHub(t *testing.T, agentPath, image string) *hub.Hub {
	t.Helper()
	b := liveBackendImage(t, t.TempDir(), image)
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hub.New(hub.Config{
		Registry: reg,
		Profiles: map[string]hub.Profile{"ci": {Backends: []string{b.Name()}, Mode: hub.ModeExec, Max: 10 * time.Minute,
			Network: sandbox.Network(envOr("SANDBOX_DOCKER_LIVE_NETWORK", "bridge")),
			Mounts:  []sandbox.Mount{{Source: agentPath, Target: "/runbox/agent", ReadOnly: true}}}},
		Clients: map[string]hub.Client{"live": {Owner: "live", Profiles: []string{"ci"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hb.Close)
	return hb
}
