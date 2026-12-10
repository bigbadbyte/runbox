package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

func init() {
	RegisterTrigger(dispatchTrigger{})
	RegisterTrigger(callTrigger{})
	RegisterTrigger(scheduleTrigger{})
	for _, e := range []string{"push", "pull_request", "pull_request_target"} {
		RegisterTrigger(refTrigger{event: e})
	}
}

// Input is a typed workflow input (workflow_dispatch, workflow_call).
type Input struct {
	Name        string
	At          Pos
	Type        string // string, number, boolean, choice, environment; runbox: list, map
	Required    bool
	Default     any
	Options     []String
	Description String
}

var inputTypes = map[string]bool{"string": true, "number": true, "boolean": true, "choice": true,
	"environment": true, "list": true, "map": true}

// decodeInputs reads `inputs:` (shared by workflow_dispatch and workflow_call).
func decodeInputs(d *Decoder, n *yaml.Node, what string) []*Input {
	var out []*Input
	d.Mapping(n, what, func(name string, k, v *yaml.Node) {
		in := &Input{Name: name, At: d.Pos(k), Type: "string"}
		decodeKeys(d, v, what+"."+name, inputKeys, in)
		if !inputTypes[in.Type] {
			d.Errorf(in.At, "%s.%s: unknown type %q (known: %s)", what, name, in.Type, strings.Join(sortedNames(inputTypes), ", "))
		}
		if in.Type == "choice" && len(in.Options) == 0 {
			d.Errorf(in.At, "%s.%s: type choice needs options", what, name)
		}
		out = append(out, in)
	})
	return out
}

var inputKeys = keys[*Input]{
	"type":        func(d *Decoder, v *yaml.Node, in *Input) { in.Type = d.Literal(v, "type").Value },
	"required":    func(d *Decoder, v *yaml.Node, in *Input) { in.Required = d.Bool(v, "required").Value },
	"default":     func(d *Decoder, v *yaml.Node, in *Input) { in.Default = d.Value(v) },
	"options":     func(d *Decoder, v *yaml.Node, in *Input) { in.Options = d.Strings(v, "options", false) },
	"description": func(d *Decoder, v *yaml.Node, in *Input) { in.Description = d.Literal(v, "description") },
	"deprecationMessage": func(d *Decoder, v *yaml.Node, in *Input) {
		d.Literal(v, "deprecationMessage")
	},
}

// Dispatch is workflow_dispatch: a manual run (API/CLI) with typed inputs.
type Dispatch struct{ Inputs []*Input }

type dispatchTrigger struct{}

func (dispatchTrigger) Event() string { return "workflow_dispatch" }
func (dispatchTrigger) Decode(d *Decoder, n *yaml.Node) any {
	out := &Dispatch{}
	decodeKeys(d, n, "on.workflow_dispatch", keys[*Dispatch]{
		"inputs": func(d *Decoder, v *yaml.Node, t *Dispatch) {
			t.Inputs = decodeInputs(d, v, "on.workflow_dispatch.inputs")
		},
	}, out)
	return out
}

// Call is workflow_call: the workflow is reusable.
type Call struct {
	Inputs  []*Input
	Outputs map[string]String
	Secrets []string
}

type callTrigger struct{}

func (callTrigger) Event() string { return "workflow_call" }
func (callTrigger) Decode(d *Decoder, n *yaml.Node) any {
	out := &Call{}
	decodeKeys(d, n, "on.workflow_call", keys[*Call]{
		"inputs": func(d *Decoder, v *yaml.Node, t *Call) { t.Inputs = decodeInputs(d, v, "on.workflow_call.inputs") },
		"outputs": func(d *Decoder, v *yaml.Node, t *Call) {
			t.Outputs = map[string]String{}
			d.Mapping(v, "on.workflow_call.outputs", func(k string, _, o *yaml.Node) {
				decodeKeys(d, o, "on.workflow_call.outputs."+k, keys[*Call]{
					"value": func(d *Decoder, v *yaml.Node, t *Call) {
						d.in(scCallOutputs, func() { t.Outputs[k] = d.String(v, "value") })
					},
					"description": func(d *Decoder, v *yaml.Node, _ *Call) { d.Literal(v, "description") },
				}, t)
			})
		},
		"secrets": func(d *Decoder, v *yaml.Node, t *Call) {
			d.Mapping(v, "on.workflow_call.secrets", func(k string, _, _ *yaml.Node) { t.Secrets = append(t.Secrets, k) })
		},
	}, out)
	return out
}

// Schedule is a list of cron lines (5 fields, UTC).
type Schedule struct{ Cron []String }

type scheduleTrigger struct{}

func (scheduleTrigger) Event() string { return "schedule" }
func (scheduleTrigger) Decode(d *Decoder, n *yaml.Node) any {
	out := &Schedule{}
	d.Sequence(n, "on.schedule", false, func(it *yaml.Node) {
		decodeKeys(d, it, "on.schedule[]", keys[*Schedule]{
			"cron": func(d *Decoder, v *yaml.Node, s *Schedule) {
				c := d.Literal(v, "cron")
				if err := checkCron(c.Value); err != "" {
					d.Errorf(c.At, "on.schedule.cron %q: %s", c.Value, err)
				}
				s.Cron = append(s.Cron, c)
			},
		}, out)
	})
	if n == nil || len(out.Cron) == 0 {
		d.Errorf(d.posOr(n), "on.schedule needs at least one cron")
	}
	return out
}

// RefFilter is push / pull_request: branch, tag, path and type filters.
type RefFilter struct {
	Branches, BranchesIgnore, Tags, TagsIgnore, Paths, PathsIgnore, Types []String
}

type refTrigger struct{ event string }

func (t refTrigger) Event() string { return t.event }
func (t refTrigger) Decode(d *Decoder, n *yaml.Node) any {
	out := &RefFilter{}
	what := "on." + t.event
	list := func(f func(*RefFilter) *[]String) func(*Decoder, *yaml.Node, *RefFilter) {
		return func(d *Decoder, v *yaml.Node, r *RefFilter) { *f(r) = d.Strings(v, what, true) }
	}
	decodeKeys(d, n, what, keys[*RefFilter]{
		"branches":        list(func(r *RefFilter) *[]String { return &r.Branches }),
		"branches-ignore": list(func(r *RefFilter) *[]String { return &r.BranchesIgnore }),
		"tags":            list(func(r *RefFilter) *[]String { return &r.Tags }),
		"tags-ignore":     list(func(r *RefFilter) *[]String { return &r.TagsIgnore }),
		"paths":           list(func(r *RefFilter) *[]String { return &r.Paths }),
		"paths-ignore":    list(func(r *RefFilter) *[]String { return &r.PathsIgnore }),
		"types":           list(func(r *RefFilter) *[]String { return &r.Types }),
	}, out)
	if len(out.Branches) > 0 && len(out.BranchesIgnore) > 0 || len(out.Paths) > 0 && len(out.PathsIgnore) > 0 ||
		len(out.Tags) > 0 && len(out.TagsIgnore) > 0 {
		d.Errorf(d.posOr(n), "%s: a filter and its -ignore form can't be used together", what)
	}
	return out
}

func (d *Decoder) posOr(n *yaml.Node) Pos {
	if n == nil {
		return d.key
	}
	return d.Pos(n)
}

// decodeOn reads `on:` as a string, a list of events or a mapping.
func decodeOn(d *Decoder, n *yaml.Node) []*Trigger {
	var out []*Trigger
	add := func(event string, k, v *yaml.Node) {
		tr := &Trigger{Event: event, At: d.Pos(k)}
		d.key = tr.At
		if kind, ok := triggers.get(event); ok {
			tr.Known, tr.Config = true, kind.Decode(d, v)
		} else {
			d.Warnf(tr.At, "on.%s: runbox accepts this event but never fires it (known: %s)", event, strings.Join(Triggers(), ", "))
		}
		out = append(out, tr)
	}
	switch n.Kind {
	case yaml.ScalarNode:
		add(n.Value, n, nil)
	case yaml.SequenceNode:
		for _, it := range n.Content {
			add(d.Literal(it, "on").Value, it, nil)
		}
	default:
		d.Mapping(n, "on", func(k string, kn, v *yaml.Node) {
			if isNull(v) {
				v = nil
			}
			add(k, kn, v)
		})
	}
	return out
}

// Schemas of the built-in triggers (SchemaTrigger).

func (dispatchTrigger) Schema() map[string]any {
	return object(schema{"inputs": mapOf(ref("input"))})
}

func (callTrigger) Schema() map[string]any {
	return object(schema{
		"inputs":  mapOf(ref("input")),
		"outputs": mapOf(object(schema{"value": ref("scalar"), "description": schema{"type": "string"}}, "value")),
		"secrets": mapOf(anyOf(schema{"type": "null"},
			object(schema{"required": ref("bool"), "description": schema{"type": "string"}}))),
	})
}

func (scheduleTrigger) Schema() map[string]any {
	cron := schema{"type": "string", "description": "5 fields: minute hour day-of-month month day-of-week (UTC)."}
	return schema{"type": "array", "minItems": 1, "items": object(schema{"cron": cron}, "cron")}
}

func (refTrigger) Schema() map[string]any {
	props := schema{}
	for _, k := range []string{"branches", "branches-ignore", "tags", "tags-ignore", "paths", "paths-ignore", "types"} {
		props[k] = ref("stringOrList")
	}
	return object(props)
}
