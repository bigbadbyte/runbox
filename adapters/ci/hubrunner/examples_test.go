package hubrunner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/bigbadbyte/runbox/cli"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/plan"
	rstore "github.com/bigbadbyte/runbox/run/store"
	"github.com/bigbadbyte/runbox/sandboxtest"
	"github.com/bigbadbyte/runbox/spec"
)

// The example hub configs (examples/hub) validate against the config schema
// and load; every example workflow (examples/workflows) runs on the first
// of them with nothing refused (fake engine, an agent that succeeds), so
// their images, volumes and runs-on labels fit it.
func TestExamples(t *testing.T) {
	cfgs, _ := filepath.Glob("../../../examples/hub/*.yaml")
	wfs, _ := filepath.Glob("../../../examples/workflows/*.yml")
	if len(cfgs) == 0 || len(wfs) < 4 {
		t.Fatal(cfgs, wfs)
	}
	for _, c := range cfgs {
		if _, err := load(c, map[string]string{}); err != nil {
			t.Errorf("%s: %v", c, err)
		}
	}
	src, err := os.ReadFile(cfgs[0])
	if err != nil {
		t.Fatal(err)
	}
	cfg, exe := fixture(t, string(src))
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc", "runc"}, Handler: (&recorder{}).handle}
	f := &factory{deps: testDeps(e, exe)}
	for _, wf := range wfs {
		t.Run(filepath.Base(wf), func(t *testing.T) { runExample(t, f, cfg, wf) })
	}
}

func runExample(t *testing.T, f *factory, cfg, path string) {
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	w, ds := spec.Parse(filepath.Base(path), src)
	p, err := plan.New(w)
	if ds.HasErrors() || err != nil {
		t.Fatalf("%s %v", ds, err)
	}
	r, err := f.runner(cli.RunContext{Config: cfg, HostEnv: map[string]string{}, File: path, Source: src, RunID: "ex",
		Caches: rstore.CacheDir{Dir: t.TempDir()}, Artifacts: rstore.ArtifactDir{Dir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	inputs := map[string]any{"version": "1.0.0"}
	rep := exec.Run(context.Background(), p, exec.Config{Runner: r, Contexts: map[string]any{"inputs": inputs}})
	for _, j := range rep.Jobs {
		for _, in := range j.Instances {
			if in.Err != nil {
				t.Errorf("%s: %v", in.Name, in.Err)
			}
		}
		if j.Err != nil || j.Result != exec.Success {
			t.Errorf("%s: %s %v", j.ID, j.Result, j.Err)
		}
	}
}
