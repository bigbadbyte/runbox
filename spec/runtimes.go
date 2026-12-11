package spec

// Built-in action runtimes (RFC 006): runs.using of action.yml.
func init() {
	for _, rt := range []ActionRuntime{compositeRuntime{}, nodeRuntime{}, dockerRuntime{}} {
		RegisterActionRuntime(rt)
	}
}

type compositeRuntime struct{}

func (compositeRuntime) Using() []string { return []string{"composite"} }
func (compositeRuntime) Check(r Reporter, runs *ActionRuns) {
	if len(runs.Steps) == 0 {
		r.Errorf(runs.At, "runs: a composite action needs steps")
	}
	for _, s := range runs.Steps {
		if s.Run != nil && s.Shell.Value == "" && s.Shell.Expr == nil {
			r.Errorf(s.At, "steps: a composite action's run step needs shell")
		}
	}
}

// NodeVersions are the runs.using values of JavaScript actions.
var NodeVersions = []string{"node12", "node16", "node20", "node24"}

type nodeRuntime struct{}

func (nodeRuntime) Using() []string { return NodeVersions }
func (nodeRuntime) Check(r Reporter, runs *ActionRuns) {
	if runs.Main == "" {
		r.Errorf(runs.At, "runs: a %s action needs main", runs.Using)
	}
}

type dockerRuntime struct{}

func (dockerRuntime) Using() []string { return []string{"docker"} }
func (dockerRuntime) Check(r Reporter, runs *ActionRuns) {
	if runs.Image == "" {
		r.Errorf(runs.At, "runs: a docker action needs image")
	}
}
