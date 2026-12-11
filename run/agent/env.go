package agent

import (
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/bigbadbyte/runbox/spec"
)

func jobStatus(s string) string {
	if s == "" {
		return Success
	}
	return s
}

func runnerArch() string {
	return map[string]string{"amd64": "X64", "arm64": "ARM64", "386": "X86", "arm": "ARM"}[runtime.GOARCH]
}

func stringsToAny(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// processEnv is a step's environment: the box's, the runbox defaults, the
// job's env, then the step's; PATH gets the GITHUB_PATH entries in front.
func (j *jobRun) processEnv(step map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range j.cfg.BaseEnv {
		out[k] = v
	}
	for k, v := range j.runnerEnv() {
		if out[k] == "" {
			out[k] = v
		}
	}
	out["CI"], out["RUNBOX"] = "true", "true"
	out["GITHUB_WORKSPACE"], out["RUNBOX_WORKSPACE"] = j.cfg.Workdir, j.cfg.Workdir
	for _, layer := range []map[string]string{j.env, step} {
		for k, v := range layer {
			out[k] = v
		}
	}
	if len(j.paths) > 0 {
		p := strings.Join(j.paths, ":")
		if out["PATH"] != "" {
			p += ":" + out["PATH"]
		}
		out["PATH"] = p
	}
	return out
}

// runnerEnv is GitHub's RUNNER_* variables (actions such as setup-go need
// RUNNER_TEMP and RUNNER_TOOL_CACHE); the box's own values win.
func (j *jobRun) runnerEnv() map[string]string {
	temp := j.cfg.BaseEnv["RUNNER_TEMP"]
	if temp == "" {
		temp = j.cfg.BaseEnv["TMPDIR"]
	}
	if temp == "" {
		temp = "/tmp"
	}
	tools := j.cfg.BaseEnv["RUNNER_TOOL_CACHE"]
	if tools == "" {
		tools = filepath.Join(temp, "runbox-toolcache")
	}
	return map[string]string{"RUNNER_OS": "Linux", "RUNNER_ARCH": runnerArch(), "RUNNER_TEMP": temp, "RUNNER_TOOL_CACHE": tools}
}

func envList(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		out = append(out, k+"="+m[k])
	}
	return out
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// defaultsRun picks a step key, else the job's defaults.run, else the
// workflow's (a composite action's steps: only their own).
func (r *stepRun) defaultsRun(step spec.String, pick func(*spec.Defaults) spec.String) spec.String {
	j := r.j
	if step.Value != "" || step.Expr != nil || r.f.outer != nil {
		return step
	}
	for _, d := range []*spec.Defaults{j.req.Job.Defaults, j.req.Workflow.Defaults} {
		if d != nil {
			if s := pick(d); s.Value != "" || s.Expr != nil {
				return s
			}
		}
	}
	return spec.String{}
}

// workdir resolves a working-directory against the workspace.
func (j *jobRun) workdir(dir string) string {
	if dir == "" {
		return j.cfg.Workdir
	}
	if filepath.IsAbs(dir) {
		return dir
	}
	return filepath.Join(j.cfg.Workdir, dir)
}
