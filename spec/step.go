package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

func decodeStep(d *Decoder, n *yaml.Node) *Step {
	s := &Step{At: d.Pos(n)}
	d.in(scStep, func() { decodeKeys(d, n, "steps[]", stepKeys, s) })
	if s.ID.Value != "" {
		d.steps = append(d.steps, s.ID.Value)
	}
	classify(d, s)
	return s
}

var stepKeys = keys[*Step]{
	"id":                func(d *Decoder, v *yaml.Node, s *Step) { s.ID = d.Literal(v, "id") },
	"name":              func(d *Decoder, v *yaml.Node, s *Step) { s.Name = d.String(v, "name") },
	"if":                func(d *Decoder, v *yaml.Node, s *Step) { s.If = d.condition(v, "if", scStepIf) },
	"run":               func(d *Decoder, v *yaml.Node, s *Step) { r := d.String(v, "run"); s.Run = &r },
	"shell":             func(d *Decoder, v *yaml.Node, s *Step) { s.Shell = d.String(v, "shell") },
	"working-directory": func(d *Decoder, v *yaml.Node, s *Step) { s.WorkingDirectory = d.String(v, "working-directory") },
	"uses":              func(d *Decoder, v *yaml.Node, s *Step) { u := d.Literal(v, "uses"); s.Uses = &u },
	"with":              func(d *Decoder, v *yaml.Node, s *Step) { s.With = d.StringMap(v, "with") },
	"env":               func(d *Decoder, v *yaml.Node, s *Step) { s.Env = d.StringMap(v, "env") },
	"timeout-minutes":   func(d *Decoder, v *yaml.Node, s *Step) { s.TimeoutMinutes = d.Number(v, "timeout-minutes") },
	"continue-on-error": func(d *Decoder, v *yaml.Node, s *Step) { s.ContinueOnError = d.Bool(v, "continue-on-error") },
	"retry":             func(d *Decoder, v *yaml.Node, s *Step) { s.Retry = decodeRetry(d, v, "retry") },
}

// classify finds the one StepKind that claims s and lets it validate.
func classify(d *Decoder, s *Step) {
	if s.Run != nil && s.Uses != nil {
		d.Errorf(s.At, "step: \"run\" and \"uses\" can't be used together")
		return
	}
	var claimed []StepKind
	for _, k := range stepKinds.all() {
		if k.Claims(s) {
			claimed = append(claimed, k)
		}
	}
	switch len(claimed) {
	case 0:
		if s.Uses != nil {
			d.Errorf(s.Uses.At, "uses: no step kind handles %q (kinds: %s)", s.Uses.Value, strings.Join(StepKinds(), ", "))
			return
		}
		d.Errorf(s.At, "step: needs \"run\" or \"uses\"")
	case 1:
		s.Kind = claimed[0].Name()
		claimed[0].Validate(d, s)
	default:
		d.Errorf(s.At, "step: claimed by several kinds (%s, %s)", claimed[0].Name(), claimed[1].Name())
	}
}
