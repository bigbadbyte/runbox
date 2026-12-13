package docker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/hubrun"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/spec"
)

// liveVolumesWorkflow: one job writes to the profile's host volume, a later
// one reads it read-only and can't write.
const liveVolumesWorkflow = `on: push
jobs:
  put:
    runs-on: x
    volumes: [{name: data, path: /data}]
    steps:
      - shell: sh
        run: echo from-put > /data/v
  get:
    runs-on: x
    needs: put
    volumes: [{name: data, path: /data, readOnly: true}]
    steps:
      - shell: sh
        run: test "$(cat /data/v)" = from-put && ! touch /data/w 2>/dev/null
`

// TestLiveHubVolumes runs runbox volumes: through run/hubrun on the live
// backend (RFC 010, QUESTIONS.md Q42: bind mounts of the profile's host
// directories).
func TestLiveHubVolumes(t *testing.T) {
	agentPath := os.Getenv("SANDBOX_DOCKER_LIVE_AGENT")
	if agentPath == "" {
		t.Skip("set SANDBOX_DOCKER_LIVE_AGENT (scripts/test-docker-live.sh)")
	}
	dir := liveVolumeDir(t)
	hb := liveVolumesHub(t, agentPath, dir)
	w, ds := spec.Parse("w.yml", []byte(liveVolumesWorkflow))
	p, err := plan.New(w)
	if ds.HasErrors() || err != nil {
		t.Fatalf("%s %v", ds, err)
	}
	r := hubrun.New(hubrun.Config{Hub: hb, Client: "live", Profile: "ci", Agent: "/runbox/agent", Prefix: "vol",
		File: "w.yml", Source: []byte(liveVolumesWorkflow), Workdir: "/tmp/ws"})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	rep := exec.Run(ctx, p, exec.Config{Runner: r})
	if rep.Result != exec.Success {
		for _, j := range rep.Jobs {
			t.Logf("%s %s %v %+v", j.ID, j.Result, j.Err, j.Instances)
		}
		t.Fatal(rep.Result)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "v")); err != nil || strings.TrimSpace(string(b)) != "from-put" {
		t.Fatalf("host file: %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "w")); err == nil {
		t.Fatal("read-only mount was written")
	}
}

// liveVolumeDir is a fresh directory the backend's daemon sees at the same
// path: under SANDBOX_DOCKER_LIVE_VOLUME_DIR with a host daemon, else a temp
// dir (the private dockerd shares the test's filesystem).
func liveVolumeDir(t *testing.T) string {
	t.Helper()
	root := os.Getenv("SANDBOX_DOCKER_LIVE_VOLUME_DIR")
	if root == "" {
		root = t.TempDir()
	}
	dir, err := os.MkdirTemp(root, "data-")
	if err == nil {
		err = os.Chmod(dir, 0o777)
	}
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func liveVolumesHub(t *testing.T, agentPath, dir string) *hub.Hub {
	t.Helper()
	b := liveBackend(t, t.TempDir())
	reg, err := sandbox.NewRegistry(b)
	if err != nil {
		t.Fatal(err)
	}
	hb, err := hub.New(hub.Config{
		Registry: reg,
		Profiles: map[string]hub.Profile{"ci": {Backends: []string{b.Name()}, Mode: hub.ModeExec, Max: 10 * time.Minute,
			Mounts:  []sandbox.Mount{{Source: agentPath, Target: "/runbox/agent", ReadOnly: true}},
			Volumes: map[string]hub.HostVolume{"data": {Path: dir}}}},
		Clients: map[string]hub.Client{"live": {Owner: "live", Profiles: []string{"ci"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(hb.Close)
	return hb
}
