package scaler

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
	"github.com/bigbadbyte/runbox/hub"
)

var ciJob = ci.Job{ID: "j-1", Name: "build", Owner: "acme", Repository: "app",
	WorkflowRef: "acme/app/.github/workflows/ci.yml@refs/heads/main", RunID: "42", Event: "push"}

// A started job is stored and survives a restart: the adopted runner gets
// it back; its completion records the result; a removed runner's entry
// is dropped, and entries of runners no longer there are pruned.
func TestJobStoreAcrossRestart(t *testing.T) {
	dir := t.TempDir()
	f := newFixture(t, func(o *Options, _ *hub.Config) { o.Jobs = OpenJobStore(dir, "root", "acme") })
	f.opts.Jobs.put("gha-acme-gone", JobInfo{Repo: "x/y"}) // a runner that vanished while down
	f.sc.SetOnline(true)
	f.event(ci.Event{Demand: 2})
	n := f.names()
	f.event(ci.Event{Demand: 1, Started: []ci.RunnerJob{{Runner: n[0], Job: ciJob}}})
	want := JobInfo{Repo: "acme/app", Workflow: "ci.yml", Job: "build", RunID: "j-1", WorkflowRunID: "42", Event: "push", Backend: "fake"}
	if got := f.sc.Jobs(); len(got) != 1 || got[n[0]] != want {
		t.Fatalf("jobs %+v", got)
	}
	f.hub.Close()
	f.startHub(f.hubConfig())
	f.opts.Jobs = OpenJobStore(dir, "root", "acme")
	f.sc = f.newScaler()
	if _, err := f.sc.Adopt(bg); err != nil {
		t.Fatal(err)
	}
	if got := f.sc.Jobs(); got[n[0]] != want || len(got) != 1 {
		t.Fatalf("adopted jobs %+v", got)
	}
	if _, ok := f.opts.Jobs.get("gha-acme-gone"); ok {
		t.Fatal("stale entry not pruned")
	}
	f.event(ci.Event{Demand: 0, Completed: []ci.RunnerJob{{Runner: n[0], Result: "success", Job: ciJob}}})
	if _, ok := OpenJobStore(dir, "root", "acme").get(n[0]); ok {
		t.Fatal("removed runner's job kept")
	}
}

// A stored job from another backend isn't given to a same-named runner.
func TestStoredJobBackend(t *testing.T) {
	js := OpenJobStore(t.TempDir(), "root", "acme")
	s := &Scaler{o: Options{Jobs: js}}
	js.put("r", JobInfo{Job: "a", Backend: "sysbox"})
	js.put("old", JobInfo{Job: "b"})
	if s.storedJob("r", "kata").Job != "" || s.storedJob("r", "sysbox").Job != "a" || s.storedJob("old", "kata").Job != "b" ||
		s.storedJob("r", "").Job != "a" || s.storedJob("none", "sysbox").Job != "" {
		t.Fatal("backend match")
	}
}

// No dir: no store, and every operation is a no-op. A broken file starts
// empty; the file name is gha-scaleset's, with path parts flattened.
func TestJobStoreFile(t *testing.T) {
	var js *JobStore = OpenJobStore("", "root", "acme")
	js.put("a", JobInfo{})
	js.drop("a")
	js.prune(nil)
	if _, ok := js.get("a"); ok || js != nil {
		t.Fatal("nil store")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "jobs-root__acme.json")
	if err := os.WriteFile(path, []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	js = OpenJobStore(dir, "root", "../acme")
	if js.path != path || len(js.m) != 0 {
		t.Fatalf("path %s entries %d", js.path, len(js.m))
	}
	js.put("a", JobInfo{Job: "x"})
	js.drop("missing")
	js.prune(map[string]bool{"a": true})
	if st, err := os.Stat(path); err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", st, err)
	}
	if j, _ := OpenJobStore(dir, "root", "acme").get("a"); j.Job != "x" {
		t.Fatalf("reload %+v", j)
	}
	if workflowFile("ci.yml") != "ci.yml" {
		t.Fatal("bare workflow ref")
	}
}
