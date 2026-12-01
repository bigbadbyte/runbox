package scaler

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/adapters/gha/ci"
)

// JobInfo identifies the job a runner is running (gha-scaleset's, rfc
// GHA-008: labels for per-runner metrics; GHA-032: volume refresh rules).
type JobInfo struct {
	Repo     string // owner/repo
	Workflow string // workflow file name (e.g. ci.yml), "" if unknown
	Job      string // job display name
	RunID    string // CI-system job id (GitHub: jobId, a UUID)
	// WorkflowRunID: the run the job belongs to (GitHub: workflowRunId);
	// Event: what triggered it.
	WorkflowRunID string `json:",omitempty"`
	Event         string `json:",omitempty"`
	// Backend: the sandbox backend the runner ran on; a stored job belongs
	// to an adopted runner only on the same backend.
	Backend string `json:",omitempty"`
	// Result: the job's result once completed.
	Result string `json:",omitempty"`
}

func jobInfo(j ci.Job, backend string) JobInfo {
	return JobInfo{Repo: j.Owner + "/" + j.Repository, Workflow: workflowFile(j.WorkflowRef), Job: j.Name, RunID: j.ID,
		WorkflowRunID: j.RunID, Event: j.Event, Backend: backend}
}

// workflowFile: "owner/repo/.github/workflows/ci.yml@refs/heads/main" -> "ci.yml".
func workflowFile(ref string) string {
	ref, _, _ = strings.Cut(ref, "@")
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		return ref[i+1:]
	}
	return ref
}

// JobStore persists which job each runner is running, so runners adopted
// after a restart keep their job (gha-scaleset's job store, rfc GHA-008).
// One small JSON file per scale set; nil disables persistence. Writes are
// best effort, as in gha-scaleset: a lost store only loses labels.
type JobStore struct {
	mu   sync.Mutex
	path string
	m    map[string]JobInfo // runner name -> job
}

// OpenJobStore loads (or creates) dir/jobs-<profile>__<scale set>.json,
// gha-scaleset's file name. dir "" = no store.
func OpenJobStore(dir, profile, scaleSet string) *JobStore {
	if dir == "" {
		return nil
	}
	_ = os.MkdirAll(dir, 0o700)
	safe := filepath.Base(filepath.Clean("/"+profile)) + "__" + filepath.Base(filepath.Clean("/"+scaleSet))
	js := &JobStore{path: filepath.Join(dir, "jobs-"+safe+".json"), m: map[string]JobInfo{}}
	if b, err := os.ReadFile(js.path); err == nil {
		_ = json.Unmarshal(b, &js.m)
	}
	return js
}

func (js *JobStore) get(runner string) (JobInfo, bool) {
	if js == nil {
		return JobInfo{}, false
	}
	js.mu.Lock()
	defer js.mu.Unlock()
	j, ok := js.m[runner]
	return j, ok
}

func (js *JobStore) put(runner string, j JobInfo) {
	if js == nil {
		return
	}
	js.mu.Lock()
	js.m[runner] = j
	js.saveLocked()
	js.mu.Unlock()
}

func (js *JobStore) drop(runner string) {
	if js == nil {
		return
	}
	js.mu.Lock()
	if _, ok := js.m[runner]; ok {
		delete(js.m, runner)
		js.saveLocked()
	}
	js.mu.Unlock()
}

// prune keeps only the given runners (called after Adopt).
func (js *JobStore) prune(keep map[string]bool) {
	if js == nil {
		return
	}
	js.mu.Lock()
	changed := false
	for n := range js.m {
		if !keep[n] {
			delete(js.m, n)
			changed = true
		}
	}
	if changed {
		js.saveLocked()
	}
	js.mu.Unlock()
}

func (js *JobStore) saveLocked() {
	b, _ := json.Marshal(js.m) // a map of plain strings always marshals
	tmp := js.path + ".tmp"
	if os.WriteFile(tmp, b, 0o600) == nil {
		_ = os.Rename(tmp, js.path)
	}
}

// storedJob: the persisted job of an adopted runner, if it ran on the same
// backend (runner names are unique per backend, not across).
func (s *Scaler) storedJob(name, backend string) JobInfo {
	j, ok := s.o.Jobs.get(name)
	if ok && (j.Backend == "" || backend == "" || j.Backend == backend) {
		return j
	}
	return JobInfo{}
}

// Jobs returns the job of every tracked runner that has one.
func (s *Scaler) Jobs() map[string]JobInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]JobInfo{}
	for n, r := range s.runners {
		if r.job != (JobInfo{}) {
			out[n] = r.job
		}
	}
	return out
}
