package metrics

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/resources"
)

type fakeRunners struct{ rs []RunnerSnapshot }

func (f *fakeRunners) Profile() (string, string)         { return "default", "bbb-ci" }
func (f *fakeRunners) RunnerSnapshots() []RunnerSnapshot { return f.rs }

func cgFixture(t *testing.T, id string) *resources.Reader {
	t.Helper()
	root := t.TempDir()
	cg := filepath.Join(root, "system.slice", "docker-"+id+".scope")
	_ = os.MkdirAll(cg, 0o755)
	w := func(f, c string) { _ = os.WriteFile(filepath.Join(cg, f), []byte(c), 0o644) }
	_ = os.WriteFile(filepath.Join(root, "cgroup.controllers"), []byte("cpu memory io\n"), 0o644)
	w("cpu.stat", "user_usec 4000000\nsystem_usec 1000000\nthrottled_usec 0\n")
	w("cpu.max", "400000 100000\n")
	w("memory.stat", "anon 1048576\nfile 0\nkernel 0\nsock 0\nshmem 0\n")
	w("memory.peak", "2097152\n")
	w("memory.max", "max\n")
	w("memory.events", "oom_kill 0\n")
	w("io.stat", "8:0 rbytes=100 wbytes=200 rios=1 wios=2\n")
	w("cpu.pressure", "some total=0\n")
	return &resources.Reader{Root: root, Proc: t.TempDir()}
}

func TestRunnerCollector(t *testing.T) {
	r := cgFixture(t, "cid1")
	disk := t.TempDir()
	_ = os.WriteFile(filepath.Join(disk, "f"), make([]byte, 8192), 0o644)
	c := NewRunnerCollector(r, func(context.Context, string) (int, error) { return 0, nil },
		func(string) []DiskDir { return []DiskDir{{Mount: "/", Path: disk}} })
	src := &fakeRunners{rs: []RunnerSnapshot{{Name: "gha-bbb-ci-1", Container: "cid1", Repo: "bigbadbyte/lib-devops", Workflow: "ci.yml", Job: "test", RunID: "42"}}}
	c.Add(src)
	c.RefreshDisk()
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	rec := New("1")
	rec.AddSegment("runners", reg)
	_, out := scrapeSeg(t, rec, "?segments=runners")
	for _, want := range []string{
		`gha_scaleset_runner_cpu_seconds_total{job="test",mode="user",profile="default",repo="bigbadbyte/lib-devops",runner="gha-bbb-ci-1",scale_set="bbb-ci",workflow="ci.yml"} 4`,
		`gha_scaleset_runner_cpu_limit_cores{`,
		`gha_scaleset_runner_memory_bytes{job="test",profile="default",repo="bigbadbyte/lib-devops",runner="gha-bbb-ci-1",scale_set="bbb-ci",type="anon",workflow="ci.yml"} 1.048576e+06`,
		`gha_scaleset_runner_io_bytes_total{device="8:0"`,
		`gha_scaleset_runner_disk_used_bytes{`,
		`gha_scaleset_runner_job_info{job="test",profile="default",repo="bigbadbyte/lib-devops",run_id="42"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s", want)
		}
	}
	// runner finishes: per-job histograms observed, runner series go away
	c.Finish("default", "bbb-ci", src.rs[0])
	src.rs = nil
	_, out = scrapeSeg(t, rec, "?segments=runners")
	if strings.Contains(out, "gha_scaleset_runner_cpu_seconds_total") {
		t.Error("series of a removed runner still exported")
	}
	for _, want := range []string{
		`gha_scaleset_job_cpu_seconds_count{job="test",profile="default",repo="bigbadbyte/lib-devops",scale_set="bbb-ci",workflow="ci.yml"} 1`,
		`gha_scaleset_job_cpu_seconds_sum{job="test",profile="default",repo="bigbadbyte/lib-devops",scale_set="bbb-ci",workflow="ci.yml"} 5`,
		`gha_scaleset_job_io_bytes_sum{job="test",op="write"`,
		`gha_scaleset_job_memory_peak_bytes_count{`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing per-job %s", want)
		}
	}
	// a runner that never ran a job is not summarised
	c.Finish("default", "bbb-ci", RunnerSnapshot{Name: "idle", Container: "cid1"})
	_, out = scrapeSeg(t, rec, "?segments=runners")
	if strings.Count(out, "gha_scaleset_job_cpu_seconds_count") != 1 {
		t.Error("idle runner summarised")
	}
}

func TestRunnerCollectorSkipsGoneContainers(t *testing.T) {
	r := cgFixture(t, "cid1")
	c := NewRunnerCollector(r, nil, nil)
	c.Add(&fakeRunners{rs: []RunnerSnapshot{{Name: "x", Container: "gone"}}})
	reg := prometheus.NewRegistry()
	reg.MustRegister(c)
	if mfs, err := reg.Gather(); err != nil || len(mfs) != 0 {
		t.Fatalf("gone container must yield nothing: %v %d", err, len(mfs))
	}
}
