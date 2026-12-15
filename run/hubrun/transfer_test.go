package hubrun

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/pack"
	"github.com/bigbadbyte/runbox/run/plan"
	"github.com/bigbadbyte/runbox/run/store"
	"github.com/bigbadbyte/runbox/sandboxtest"
	"github.com/bigbadbyte/runbox/spec"
)

// boxHandler plays the agent binary with its pack and unpack commands
// (packFail: they fail).
func boxHandler(t *testing.T, packFail bool) sandboxtest.Handler {
	return func(ctx context.Context, p sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		switch {
		case len(p.Args) > 1 && packFail:
			_, _ = p.Stderr.Write([]byte("no space\n"))
			return sandbox.ExitStatus{Code: 1}, nil
		case len(p.Args) > 1 && p.Args[1] == "pack":
			if err := pack.Pack(p.Stdout, p.Args[2:]); errors.Is(err, pack.ErrEmpty) {
				return sandbox.ExitStatus{Code: agent.ExitNothing}, nil
			}
			return sandbox.ExitStatus{}, nil
		case len(p.Args) > 1 && p.Args[1] == "pack-files":
			b, _ := io.ReadAll(p.Stdin)
			return sandbox.ExitStatus{}, pack.PackFiles(p.Stdout, p.Args[2], strings.Split(string(b), "\x00"))
		case len(p.Args) > 1:
			return sandbox.ExitStatus{}, pack.Unpack(p.Stdin, p.Args[2:])
		}
		dec := json.NewDecoder(p.Stdin)
		in, req, err := agent.DecodeInput(dec)
		if err != nil {
			return sandbox.ExitStatus{Code: agent.ExitBadInput}, nil
		}
		sink := agent.NewJSONSink(p.Stdout)
		cfg := agent.Config{Host: agent.OSHost{TempDir: t.TempDir()}, Sink: sink, Workdir: in.Workdir,
			BaseEnv: map[string]string{"PATH": os.Getenv("PATH")}}
		if len(in.Stores) > 0 {
			cfg.Transfers = agent.NewRemote(sink, dec, in.Stores)
		}
		return sandbox.ExitStatus{Code: agent.ExitCode(agent.Run(ctx, cfg, req).Conclusion)}, nil
	}
}

const cacheFlow = `on: push
jobs:
  a:
    runs-on: x
    caches: [{key: k, paths: [dir]}]
    steps:
      - shell: sh
        run: test -f dir/f && echo restored || { mkdir -p dir && echo x > dir/f; }
`

func runCaches(t *testing.T, h sandboxtest.Handler, caches store.Caches, ws string) (*exec.Report, []string) {
	t.Helper()
	w, _ := spec.Parse("w.yml", []byte(cacheFlow))
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	r := New(Config{Hub: newHub(t, h), Client: "cli", Profile: "ci", Agent: "/a", Prefix: "t", File: "w.yml",
		Source: []byte(cacheFlow), Workdir: ws, Caches: caches, Events: func(_ string, e agent.Event) {
			mu.Lock()
			defer mu.Unlock()
			if e.Type == agent.EvRequest {
				t.Error("request passed on")
			}
			if e.Type == agent.EvLog || e.Type == agent.EvAnnot {
				logs = append(logs, e.Text)
			}
		}})
	return exec.Run(context.Background(), p, exec.Config{Runner: r}), logs
}

func TestCachesInTheBox(t *testing.T) {
	caches := store.CacheDir{Dir: t.TempDir()}
	rep, logs := runCaches(t, boxHandler(t, false), caches, t.TempDir())
	if rep.Result != exec.Success || !strings.Contains(strings.Join(logs, "|"), "Cache saved with key: k") {
		t.Fatal(rep.Result, logs)
	}
	rep, logs = runCaches(t, boxHandler(t, false), caches, t.TempDir())
	if all := strings.Join(logs, "|"); rep.Result != exec.Success || !strings.Contains(all, "restored|") ||
		!strings.Contains(all, "Cache hit occurred") {
		t.Fatal(rep.Result, logs)
	}
}

func TestCachesPackFails(t *testing.T) {
	rep, logs := runCaches(t, boxHandler(t, true), store.CacheDir{Dir: t.TempDir()}, t.TempDir())
	if rep.Result != exec.Success || !strings.Contains(strings.Join(logs, "|"), "no space") {
		t.Fatal(rep.Result, logs)
	}
}

func TestCachesRefusedWithoutStore(t *testing.T) {
	rep, _ := runCaches(t, boxHandler(t, false), nil, t.TempDir())
	if rep.Result != exec.Failure || !errors.Is(rep.Jobs[0].Err, ErrUnsupported) && !strings.Contains(rep.Jobs[0].Instances[0].Err.Error(), "caches") {
		t.Fatal(rep.Jobs[0])
	}
}

func TestUnexpectedRequest(t *testing.T) {
	var rp *replies
	if err := rp.answer(context.Background(), agent.Event{Type: agent.EvRequest}); err == nil {
		t.Fatal("no replier")
	}
	rp.close()
}

func TestBoxPackerExecFails(t *testing.T) {
	r := New(Config{Hub: newHub(t, boxHandler(t, false)), Client: "cli", Agent: "/a"})
	p := boxPacker{r: r, h: "nope"}
	if err := p.Pack(context.Background(), nil, []string{"/x"}); err == nil {
		t.Fatal("exec")
	}
}

const artifactFlow = `on: push
jobs:
  up:
    runs-on: x
    steps:
      - shell: sh
        run: mkdir -p out/sub && echo hi > out/sub/f
      - uses: actions/upload-artifact@v4
        with: {name: bits, path: out}
  down:
    runs-on: x
    needs: up
    steps:
      - uses: actions/download-artifact@v4
        with: {name: bits, path: got}
      - shell: sh
        run: cat got/sub/f
`

func TestArtifactsAcrossJobs(t *testing.T) {
	w, _ := spec.Parse("w.yml", []byte(artifactFlow))
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	arts := store.ArtifactDir{Dir: t.TempDir()}
	r := New(Config{Hub: newHub(t, boxHandler(t, false)), Client: "cli", Profile: "ci", Agent: "/a", Prefix: "t", File: "w.yml",
		Source: []byte(artifactFlow), Workdir: t.TempDir(), Artifacts: arts, RunID: "r9", Events: func(_ string, e agent.Event) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, e.Text)
		}})
	rep := exec.Run(context.Background(), p, exec.Config{Runner: r})
	if all := strings.Join(logs, "|"); rep.Result != exec.Success || !strings.Contains(all, "|hi|") {
		t.Fatal(rep.Result, all)
	}
	if names, _ := arts.List(context.Background(), "r9"); strings.Join(names, ",") != "bits" {
		t.Fatal(names)
	}
}

const seedFlow = `on: push
jobs:
  a:
    runs-on: x
    steps:
      - shell: sh
        run: cat src/f
`

func runSeed(t *testing.T, packFail bool, seed string) (*exec.Report, []string) {
	t.Helper()
	w, _ := spec.Parse("w.yml", []byte(seedFlow))
	p, err := plan.New(w)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	r := New(Config{Hub: newHub(t, boxHandler(t, packFail)), Client: "cli", Profile: "ci", Agent: "/a", Prefix: "t",
		File: "w.yml", Source: []byte(seedFlow), Workdir: t.TempDir(), Seed: seed, Events: func(_ string, e agent.Event) {
			mu.Lock()
			defer mu.Unlock()
			logs = append(logs, e.Text)
		}})
	return exec.Run(context.Background(), p, exec.Config{Runner: r}), logs
}

// Seed (runbox run's directory) is in the box's workspace before the steps.
func TestSeedWorkspace(t *testing.T) {
	seed := t.TempDir()
	if err := os.MkdirAll(seed+"/src", 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(seed+"/src/f", []byte("seeded\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rep, logs := runSeed(t, false, seed); rep.Result != exec.Success || !strings.Contains(strings.Join(logs, "|"), "seeded") {
		t.Fatal(rep.Result, logs)
	}
	rep, _ := runSeed(t, true, seed)
	if in := rep.Jobs[0].Instances[0]; rep.Result != exec.Failure || in.Err == nil || !strings.Contains(in.Err.Error(), "no space") {
		t.Fatal(rep.Result, in.Err)
	}
	// an empty or missing seed is skipped: the step runs (and fails on its own)
	for _, s := range []string{t.TempDir(), seed + "/none"} {
		if rep, _ := runSeed(t, true, s); rep.Jobs[0].Instances[0].Err != nil {
			t.Fatal(s, rep.Jobs[0].Instances[0].Err)
		}
	}
}
