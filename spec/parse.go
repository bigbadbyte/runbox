package spec

import (
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/bigbadbyte/runbox/spec/expr"
)

// APIVersion is the runbox-native header value that enables strict mode.
const APIVersion = "runbox/v1"

// Parse reads a workflow. file names it in diagnostics. The workflow is
// returned even with errors (as far as it could be read).
func Parse(file string, src []byte) (*Workflow, Diagnostics) {
	d := &Decoder{collector: collector{file: file}, lines: strings.Split(string(src), "\n")}
	w := &Workflow{}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		d.Errorf(yamlErrPos(err), "yaml: %s", yamlErrMsg(err))
		return w, d.diags.sorted()
	}
	if len(doc.Content) == 0 {
		d.Errorf(Pos{Line: 1, Col: 1}, "empty document")
		return w, d.diags.sorted()
	}
	root := doc.Content[0]
	d.strict = header(root) != ""
	decodeKeys(d, root, "workflow", workflowKeys, w)
	validate(d, w, root)
	d.checkPending()
	return w, d.diags.sorted()
}

// header returns the apiVersion value of a mapping root, or "".
func header(root *yaml.Node) string {
	if root.Kind != yaml.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "apiVersion" {
			return root.Content[i+1].Value
		}
	}
	return ""
}

var workflowKeys = keys[*Workflow]{
	"permissions": ignored[*Workflow](whyPermissions),
	"apiVersion": func(d *Decoder, v *yaml.Node, w *Workflow) {
		w.APIVersion = d.Literal(v, "apiVersion").Value
		if w.APIVersion != APIVersion {
			d.Errorf(d.Pos(v), "apiVersion: want %q, got %q", APIVersion, w.APIVersion)
		}
	},
	"kind": func(d *Decoder, v *yaml.Node, w *Workflow) {
		w.Kind = d.Literal(v, "kind").Value
		if w.Kind != "Workflow" {
			d.Errorf(d.Pos(v), "kind: want \"Workflow\", got %q", w.Kind)
		}
	},
	"name": func(d *Decoder, v *yaml.Node, w *Workflow) { w.Name = d.Literal(v, "name") },
	"run-name": func(d *Decoder, v *yaml.Node, w *Workflow) {
		d.in(scWorkflow, func() { w.RunName = d.String(v, "run-name") })
	},
	"on": func(d *Decoder, v *yaml.Node, w *Workflow) { w.On = decodeOn(d, v) },
	"env": func(d *Decoder, v *yaml.Node, w *Workflow) {
		d.in(scWorkflowEnv, func() { w.Env = d.StringMap(v, "env") })
	},
	"defaults": func(d *Decoder, v *yaml.Node, w *Workflow) {
		d.in(scWorkflowEnv, func() { w.Defaults = decodeDefaults(d, v, "defaults") })
	},
	"concurrency": func(d *Decoder, v *yaml.Node, w *Workflow) {
		d.in(scWorkflow, func() { w.Concurrency = decodeConcurrency(d, v, "concurrency") })
	},
	"jobs": func(d *Decoder, v *yaml.Node, w *Workflow) {
		d.Mapping(v, "jobs", func(id string, k, jv *yaml.Node) { w.Jobs = append(w.Jobs, decodeJob(d, id, k, jv)) })
	},
}

func decodeDefaults(d *Decoder, n *yaml.Node, what string) *Defaults {
	out := &Defaults{}
	decodeKeys(d, n, what, keys[*Defaults]{
		"run": func(d *Decoder, v *yaml.Node, o *Defaults) {
			decodeKeys(d, v, what+".run", keys[*Defaults]{
				"shell":             func(d *Decoder, v *yaml.Node, o *Defaults) { o.Shell = d.String(v, "shell") },
				"working-directory": func(d *Decoder, v *yaml.Node, o *Defaults) { o.WorkingDirectory = d.String(v, "working-directory") },
			}, o)
		},
	}, out)
	return out
}

func decodeConcurrency(d *Decoder, n *yaml.Node, what string) *Concurrency {
	out := &Concurrency{}
	if n.Kind == yaml.ScalarNode {
		out.Group = d.String(n, what)
		return out
	}
	decodeKeys(d, n, what, keys[*Concurrency]{
		"group": func(d *Decoder, v *yaml.Node, c *Concurrency) { c.Group = d.String(v, what+".group") },
		"cancel-in-progress": func(d *Decoder, v *yaml.Node, c *Concurrency) {
			c.CancelInProgress = *d.Bool(v, what+".cancel-in-progress")
		},
	}, out)
	return out
}

// condition decodes `if:`. GitHub allows the bare expression (no ${{ }}).
func (d *Decoder) condition(n *yaml.Node, what string, sc scopeID) *String {
	var out String
	d.in(sc, func() { out = d.String(n, what) })
	if out.Expr != nil || n.Kind != yaml.ScalarNode || isNull(n) {
		return &out
	}
	e, err := expr.Parse(n.Value)
	if err != nil {
		pe := err.(*expr.Error)
		d.Errorf(d.offsetPos(n, pe.Pos), "%s: expression: %s", what, pe.Msg)
		return &out
	}
	out.Expr = &expr.Template{Parts: []expr.Part{{Expr: e, Src: n.Value}}}
	d.pending = append(d.pending, pending{node: n, tmpl: out.Expr, scope: sc, job: d.job, steps: d.steps[:len(d.steps):len(d.steps)]})
	return &out
}

func yamlErrPos(err error) Pos {
	var line int
	msg := err.Error()
	if i := strings.Index(msg, "line "); i >= 0 {
		for _, c := range msg[i+5:] {
			if c < '0' || c > '9' {
				break
			}
			line = line*10 + int(c-'0')
		}
	}
	return Pos{Line: line, Col: 1}
}

func yamlErrMsg(err error) string {
	return strings.TrimPrefix(err.Error(), "yaml: ")
}
