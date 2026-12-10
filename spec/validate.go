package spec

import (
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

var idRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// validate checks cross-key rules once the whole document is read.
func validate(d *Decoder, w *Workflow, root *yaml.Node) {
	if root.Kind != yaml.MappingNode {
		return
	}
	if w.On == nil {
		d.Errorf(d.Pos(root), "workflow: needs \"on\"")
	}
	if len(w.Jobs) == 0 {
		d.Errorf(d.Pos(root), "workflow: needs at least one job")
	}
	for _, j := range w.Jobs {
		validateJob(d, w, j)
	}
	checkCycles(d, w)
}

func validateJob(d *Decoder, w *Workflow, j *Job) {
	if !idRe.MatchString(j.ID) {
		d.Errorf(j.At, "jobs.%s: a job id starts with a letter or _ and has only letters, digits, - and _", j.ID)
	}
	for _, n := range j.Needs {
		if w.Job(n.Value) == nil {
			d.Errorf(n.At, "jobs.%s.needs: unknown job %q", j.ID, n.Value)
		}
	}
	validateJobShape(d, j)
}

// validateJobShape: steps or a reusable workflow, and a runner.
func validateJobShape(d *Decoder, j *Job) {
	switch {
	case j.Uses.Value != "" && len(j.Steps) > 0:
		d.Errorf(j.At, "jobs.%s: \"uses\" (a reusable workflow) and \"steps\" can't be used together", j.ID)
	case j.Uses.Value == "" && len(j.Steps) == 0:
		d.Errorf(j.At, "jobs.%s: needs \"steps\" or \"uses\"", j.ID)
	case j.Uses.Value == "" && len(j.RunsOn) == 0 && j.RunsOnGroup.Value == "":
		d.Errorf(j.At, "jobs.%s: needs \"runs-on\"", j.ID)
	}
	if (j.CallSecrets != nil || j.InheritSecrets) && j.Uses.Value == "" {
		d.Errorf(j.At, "jobs.%s.secrets: a mapping or \"inherit\" needs \"uses\"; runbox's allow-list is a list", j.ID)
	}
	validateStepIDs(d, j)
}

func validateStepIDs(d *Decoder, j *Job) {
	seen := map[string]bool{}
	for _, s := range j.Steps {
		if id := s.ID.Value; id != "" {
			if seen[id] {
				d.Errorf(s.ID.At, "jobs.%s: duplicate step id %q", j.ID, id)
			}
			seen[id] = true
		}
	}
}

// checkCycles reports a needs cycle once, at the first job on it.
func checkCycles(d *Decoder, w *Workflow) {
	state := map[string]int{} // 0 new, 1 visiting, 2 done
	var visit func(j *Job, path []string) bool
	visit = func(j *Job, path []string) bool {
		switch state[j.ID] {
		case 1:
			d.Errorf(j.At, "jobs: needs cycle %s -> %s", strings.Join(path, " -> "), j.ID)
			return true
		case 2:
			return false
		}
		state[j.ID] = 1
		for _, n := range j.Needs {
			if dep := w.Job(n.Value); dep != nil && visit(dep, append(path, j.ID)) {
				return true
			}
		}
		state[j.ID] = 2
		return false
	}
	for _, j := range w.Jobs {
		if visit(j, nil) {
			return
		}
	}
}
