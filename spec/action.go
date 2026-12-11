package spec

import (
	"strings"

	"gopkg.in/yaml.v3"
)

// Action is an action's metadata file (action.yml, RFC 006): its inputs,
// outputs and how it runs. Expressions in it are checked against the
// contexts an action sees (no secrets; inputs and steps are its own).
type Action struct {
	Name, Description string
	Inputs            map[string]ActionInput
	Outputs           map[string]ActionOutput
	Runs              ActionRuns
}

// ActionInput is one of inputs:. Default may hold expressions.
type ActionInput struct {
	At          Pos
	Description string
	Required    bool
	Default     *String
	Deprecated  string // deprecationMessage
}

// ActionOutput is one of outputs:; Value is a composite action's.
type ActionOutput struct {
	Description string
	Value       String
}

// ActionRuns is runs:. Using picks the runtime (RegisterActionRuntime);
// each runtime reads only its own keys.
type ActionRuns struct {
	At              Pos
	Using           string
	Main, Pre, Post string // JavaScript actions
	PreIf, PostIf   *String
	Steps           []*Step // composite actions
	Image           string  // docker actions: Dockerfile or docker://image
	Args            []String
	Entrypoint      string
	PreEntrypoint   string
	PostEntrypoint  string
	Env             map[string]String
}

// ActionRuntime is a runs.using value; Check reports what that runtime
// needs from runs:. Adding one is a new type plus RegisterActionRuntime.
type ActionRuntime interface {
	Using() []string
	Check(r Reporter, runs *ActionRuns)
}

var actionRuntimes registry[ActionRuntime]

// RegisterActionRuntime adds a runtime under each of its using names.
// Duplicates panic.
func RegisterActionRuntime(rt ActionRuntime) {
	for _, u := range rt.Using() {
		actionRuntimes.add(u, rt, "action runtime")
	}
}

// ActionRuntimes returns the registered runs.using names, sorted.
func ActionRuntimes() []string { return actionRuntimes.names() }

// actionScopes: an action sees no secrets (GitHub passes them as inputs).
var actionScopes = func() [len(scopeContexts)][]string {
	var out [len(scopeContexts)][]string
	ctx := []string{"github", "runbox", "inputs", "vars", "needs", "strategy", "matrix", "job", "runner", "env", "steps"}
	for i := range out {
		out[i] = ctx
	}
	return out
}()

// ParseAction reads an action's metadata. file names it in diagnostics.
// Keys GitHub may add later are warned, not refused: actions are written
// for GitHub, not for runbox.
func ParseAction(file string, src []byte) (*Action, Diagnostics) {
	d := &Decoder{collector: collector{file: file}, lines: strings.Split(string(src), "\n"), scopes: &actionScopes}
	a := &Action{Inputs: map[string]ActionInput{}, Outputs: map[string]ActionOutput{}}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		d.Errorf(yamlErrPos(err), "yaml: %s", yamlErrMsg(err))
		return a, d.diags.sorted()
	}
	if len(doc.Content) == 0 {
		d.Errorf(Pos{Line: 1, Col: 1}, "empty document")
		return a, d.diags.sorted()
	}
	d.scope = scStep
	decodeLoose(d, doc.Content[0], "action", actionKeys, a)
	if a.Runs.Using == "" {
		d.Errorf(Pos{Line: 1, Col: 1}, "action: runs.using is required")
	}
	d.checkPending()
	return a, d.diags.sorted()
}

var actionKeys = keys[*Action]{
	"name":        func(d *Decoder, v *yaml.Node, a *Action) { a.Name = d.Literal(v, "name").Value },
	"description": func(d *Decoder, v *yaml.Node, a *Action) { a.Description = d.Literal(v, "description").Value },
	"author":      func(*Decoder, *yaml.Node, *Action) {},
	"branding":    func(*Decoder, *yaml.Node, *Action) {},
	"inputs": func(d *Decoder, v *yaml.Node, a *Action) {
		d.Mapping(v, "inputs", func(k string, kn, iv *yaml.Node) {
			in := ActionInput{At: d.Pos(kn)}
			decodeLoose(d, iv, "inputs."+k, actionInputKeys, &in)
			a.Inputs[k] = in
		})
	},
	"outputs": func(d *Decoder, v *yaml.Node, a *Action) {
		d.Mapping(v, "outputs", func(k string, _, ov *yaml.Node) {
			var out ActionOutput
			decodeLoose(d, ov, "outputs."+k, actionOutputKeys, &out)
			a.Outputs[k] = out
		})
	},
	"runs": func(d *Decoder, v *yaml.Node, a *Action) { decodeRuns(d, v, &a.Runs) },
}

var actionInputKeys = keys[*ActionInput]{
	"description": func(d *Decoder, v *yaml.Node, in *ActionInput) { in.Description = d.Literal(v, "description").Value },
	"required":    func(d *Decoder, v *yaml.Node, in *ActionInput) { in.Required = looseBool(v) },
	"default":     func(d *Decoder, v *yaml.Node, in *ActionInput) { s := d.String(v, "default"); in.Default = &s },
	"deprecationMessage": func(d *Decoder, v *yaml.Node, in *ActionInput) {
		in.Deprecated = d.Literal(v, "deprecationMessage").Value
	},
}

var actionOutputKeys = keys[*ActionOutput]{
	"description": func(d *Decoder, v *yaml.Node, o *ActionOutput) { o.Description = d.Literal(v, "description").Value },
	"value":       func(d *Decoder, v *yaml.Node, o *ActionOutput) { o.Value = d.String(v, "value") },
}

// looseBool is GitHub's reading of required: true, "true" (any case).
func looseBool(n *yaml.Node) bool { return strings.EqualFold(strings.TrimSpace(n.Value), "true") }

func decodeRuns(d *Decoder, n *yaml.Node, r *ActionRuns) {
	r.At = d.Pos(n)
	decodeLoose(d, n, "runs", runsKeys, r)
	if r.Using == "" {
		return
	}
	rt, ok := actionRuntimes.get(r.Using)
	if !ok {
		d.Errorf(r.At, "runs.using: unknown %q (known: %s)", r.Using, strings.Join(ActionRuntimes(), ", "))
		return
	}
	rt.Check(d, r)
}

var runsKeys = keys[*ActionRuns]{
	"using":          func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Using = strings.ToLower(d.Literal(v, "using").Value) },
	"main":           func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Main = d.Literal(v, "main").Value },
	"pre":            func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Pre = d.Literal(v, "pre").Value },
	"post":           func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Post = d.Literal(v, "post").Value },
	"pre-if":         func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.PreIf = d.condition(v, "pre-if", scStepIf) },
	"post-if":        func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.PostIf = d.condition(v, "post-if", scStepIf) },
	"image":          func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Image = d.Literal(v, "image").Value },
	"args":           func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Args = d.Strings(v, "args", false) },
	"entrypoint":     func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Entrypoint = d.Literal(v, "entrypoint").Value },
	"pre-entrypoint": func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.PreEntrypoint = d.Literal(v, "pre-entrypoint").Value },
	"post-entrypoint": func(d *Decoder, v *yaml.Node, r *ActionRuns) {
		r.PostEntrypoint = d.Literal(v, "post-entrypoint").Value
	},
	"env": func(d *Decoder, v *yaml.Node, r *ActionRuns) { r.Env = d.StringMap(v, "env") },
	"steps": func(d *Decoder, v *yaml.Node, r *ActionRuns) {
		d.Sequence(v, "steps", false, func(it *yaml.Node) { r.Steps = append(r.Steps, decodeStep(d, it)) })
	},
}

// decodeLoose is decodeKeys that warns about unknown keys.
func decodeLoose[T any](d *Decoder, n *yaml.Node, what string, table keys[T], into T) {
	d.Mapping(n, what, func(k string, kn, v *yaml.Node) {
		fn, ok := table[k]
		if !ok {
			d.Warnf(d.Pos(kn), "%s: unknown key %q is ignored", what, k)
			return
		}
		d.key, d.keyPath = d.Pos(kn), what+"."+k
		fn(d, v, into)
	})
}
