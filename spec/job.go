package spec

import "gopkg.in/yaml.v3"

const whyPermissions = "the job token is runbox's own and has no GitHub scopes"

func decodeJob(d *Decoder, id string, k, n *yaml.Node) *Job {
	j := &Job{ID: id, At: d.Pos(k)}
	d.job, d.steps = j, nil
	defer func() { d.job, d.steps = nil, nil }()
	d.in(scJob, func() { decodeKeys(d, n, "jobs."+id, jobKeys, j) })
	return j
}

func strField(name string, f func(*Job) *String) func(*Decoder, *yaml.Node, *Job) {
	return func(d *Decoder, v *yaml.Node, j *Job) { *f(j) = d.String(v, name) }
}

var jobKeys = keys[*Job]{
	"permissions": ignored[*Job](whyPermissions),
	"environment": func(d *Decoder, v *yaml.Node, j *Job) { j.Environment = decodeEnvironment(d, v) },
	"name":        strField("name", func(j *Job) *String { return &j.Name }),
	"runs-on":     func(d *Decoder, v *yaml.Node, j *Job) { decodeRunsOn(d, v, j) },
	"needs":       func(d *Decoder, v *yaml.Node, j *Job) { j.Needs = literals(d, v, "needs") },
	"if":          func(d *Decoder, v *yaml.Node, j *Job) { j.If = d.condition(v, "if", scJobIf) },
	"env":         func(d *Decoder, v *yaml.Node, j *Job) { j.Env = d.StringMap(v, "env") },
	"defaults": func(d *Decoder, v *yaml.Node, j *Job) {
		j.Defaults = decodeDefaults(d, v, "defaults")
	},
	"container": func(d *Decoder, v *yaml.Node, j *Job) { j.Container = decodeContainer(d, v, "container") },
	"services": func(d *Decoder, v *yaml.Node, j *Job) {
		j.Services = map[string]*Container{}
		d.Mapping(v, "services", func(name string, _, sv *yaml.Node) {
			j.Services[name] = decodeContainer(d, sv, "services."+name)
		})
	},
	"strategy": func(d *Decoder, v *yaml.Node, j *Job) {
		d.in(scStrategy, func() { j.Strategy = decodeStrategy(d, v) })
	},
	"timeout-minutes":   func(d *Decoder, v *yaml.Node, j *Job) { j.TimeoutMinutes = d.Number(v, "timeout-minutes") },
	"continue-on-error": func(d *Decoder, v *yaml.Node, j *Job) { j.ContinueOnError = d.Bool(v, "continue-on-error") },
	"outputs": func(d *Decoder, v *yaml.Node, j *Job) {
		d.in(scJobOutputs, func() { j.Outputs = d.StringMap(v, "outputs") })
	},
	"steps": func(d *Decoder, v *yaml.Node, j *Job) {
		d.Sequence(v, "steps", false, func(it *yaml.Node) { j.Steps = append(j.Steps, decodeStep(d, it)) })
	},
	"concurrency": func(d *Decoder, v *yaml.Node, j *Job) { j.Concurrency = decodeConcurrency(d, v, "concurrency") },
	"uses":        func(d *Decoder, v *yaml.Node, j *Job) { j.Uses = d.Literal(v, "uses") },
	"with":        func(d *Decoder, v *yaml.Node, j *Job) { j.With = d.StringMap(v, "with") },
	"secrets":     func(d *Decoder, v *yaml.Node, j *Job) { decodeJobSecrets(d, v, j) },
	"resources":   func(d *Decoder, v *yaml.Node, j *Job) { j.Ext.Resources = decodeResources(d, v) },
	"sandbox":     func(d *Decoder, v *yaml.Node, j *Job) { j.Ext.Sandbox = decodeSandbox(d, v) },
	"volumes":     func(d *Decoder, v *yaml.Node, j *Job) { j.Ext.Volumes = decodeVolumes(d, v) },
	"caches":      func(d *Decoder, v *yaml.Node, j *Job) { j.Ext.Caches = decodeCaches(d, v) },
	"retry":       func(d *Decoder, v *yaml.Node, j *Job) { j.Ext.Retry = decodeRetry(d, v, "retry") },
	"queue":       func(d *Decoder, v *yaml.Node, j *Job) { j.Ext.Queue = decodeQueue(d, v) },
}

// literals is a list of plain names (or one name).
func literals(d *Decoder, n *yaml.Node, what string) []String {
	var out []String
	d.Sequence(n, what, true, func(it *yaml.Node) { out = append(out, d.Literal(it, what)) })
	return out
}

// decodeRunsOn: a label, a list of labels, or {group, labels}.
func decodeRunsOn(d *Decoder, n *yaml.Node, j *Job) {
	if n.Kind != yaml.MappingNode {
		j.RunsOn = d.Strings(n, "runs-on", true)
		return
	}
	decodeKeys(d, n, "runs-on", keys[*Job]{
		"group":  strField("runs-on.group", func(j *Job) *String { return &j.RunsOnGroup }),
		"labels": func(d *Decoder, v *yaml.Node, j *Job) { j.RunsOn = d.Strings(v, "runs-on.labels", true) },
	}, j)
}

// decodeJobSecrets: a list is runbox's allow-list; a mapping or "inherit"
// is GitHub's secrets for a reusable workflow (with uses:).
func decodeJobSecrets(d *Decoder, n *yaml.Node, j *Job) {
	switch {
	case n.Kind == yaml.SequenceNode:
		j.Ext.Secrets = literals(d, n, "secrets")
		if j.Ext.Secrets == nil {
			j.Ext.Secrets = []String{}
		}
	case n.Kind == yaml.ScalarNode && n.Value == "inherit":
		j.InheritSecrets = true
	case n.Kind == yaml.MappingNode:
		j.CallSecrets = d.StringMap(n, "secrets")
	default:
		d.Errorf(d.Pos(n), "secrets: want a list of secret names (runbox), a mapping or \"inherit\" (with uses:)")
	}
}

func decodeContainer(d *Decoder, n *yaml.Node, what string) *Container {
	c := &Container{}
	if n.Kind == yaml.ScalarNode {
		c.Image = d.String(n, what)
		return c
	}
	decodeKeys(d, n, what, keys[*Container]{
		"image":       func(d *Decoder, v *yaml.Node, c *Container) { c.Image = d.String(v, what+".image") },
		"env":         func(d *Decoder, v *yaml.Node, c *Container) { c.Env = d.StringMap(v, what+".env") },
		"ports":       func(d *Decoder, v *yaml.Node, c *Container) { c.Ports = d.Strings(v, what+".ports", false) },
		"volumes":     func(d *Decoder, v *yaml.Node, c *Container) { c.Volumes = d.Strings(v, what+".volumes", false) },
		"options":     func(d *Decoder, v *yaml.Node, c *Container) { c.Options = d.String(v, what+".options") },
		"credentials": func(d *Decoder, v *yaml.Node, c *Container) { c.Credentials = d.StringMap(v, what+".credentials") },
	}, c)
	return c
}

func decodeStrategy(d *Decoder, n *yaml.Node) *Strategy {
	s := &Strategy{}
	decodeKeys(d, n, "strategy", keys[*Strategy]{
		"matrix":       func(d *Decoder, v *yaml.Node, s *Strategy) { s.Matrix = decodeMatrix(d, v) },
		"fail-fast":    func(d *Decoder, v *yaml.Node, s *Strategy) { s.FailFast = d.Bool(v, "strategy.fail-fast") },
		"max-parallel": func(d *Decoder, v *yaml.Node, s *Strategy) { s.MaxParallel = d.Number(v, "strategy.max-parallel") },
	}, s)
	return s
}

// decodeMatrix: dimensions (lists or expressions), include, exclude, the
// runbox `from:`, or the whole matrix as one expression.
func decodeMatrix(d *Decoder, n *yaml.Node) *Matrix {
	m := &Matrix{Dims: map[string]any{}, At: d.Pos(n)}
	if n.Kind == yaml.ScalarNode {
		s := d.String(n, "strategy.matrix")
		m.Expr = &s
		return m
	}
	d.Mapping(n, "strategy.matrix", func(k string, _, v *yaml.Node) {
		switch k {
		case "include", "exclude":
			list := matrixList(d, v, k)
			if k == "include" {
				m.Include = list
			} else {
				m.Exclude = list
			}
		case "from":
			s := d.String(v, "strategy.matrix.from")
			m.From = &s
		default:
			m.Dims[k] = matrixDim(d, v, k)
			m.Keys = append(m.Keys, k)
		}
	})
	return m
}

func matrixList(d *Decoder, n *yaml.Node, k string) []any {
	if n.Kind == yaml.ScalarNode {
		return []any{d.String(n, "strategy.matrix."+k).Value}
	}
	if n.Kind != yaml.SequenceNode {
		d.Errorf(d.Pos(n), "strategy.matrix.%s: want a list of mappings, got %s", k, kindName(n))
		return nil
	}
	return d.Value(n).([]any)
}

func matrixDim(d *Decoder, n *yaml.Node, k string) any {
	if n.Kind == yaml.SequenceNode {
		return d.Value(n)
	}
	s := d.String(n, "strategy.matrix."+k)
	if s.Expr == nil {
		d.Errorf(d.Pos(n), "strategy.matrix.%s: want a list or an expression", k)
	}
	return s.Value
}

// decodeEnvironment: a name, or {name, url}.
func decodeEnvironment(d *Decoder, n *yaml.Node) *Environment {
	out := &Environment{}
	if n.Kind != yaml.MappingNode {
		out.Name = d.String(n, "environment")
	} else {
		decodeKeys(d, n, "environment", keys[*Environment]{
			"name": func(d *Decoder, v *yaml.Node, e *Environment) { e.Name = d.String(v, "environment.name") },
			"url": func(d *Decoder, v *yaml.Node, e *Environment) {
				d.in(scJobOutputs, func() { e.URL = d.String(v, "environment.url") }) // after the job: steps too
			},
		}, out)
	}
	if out.Name.Value == "" && out.Name.Expr == nil {
		d.Errorf(d.posOr(n), "environment: needs a name")
	}
	return out
}
