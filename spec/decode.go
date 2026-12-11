package spec

import (
	"sort"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/bigbadbyte/runbox/spec/expr"
)

// Decoder turns yaml.v3 nodes into spec values and reports problems with
// positions. Step kinds and triggers registered from outside use it too.
type Decoder struct {
	collector
	lines   []string
	scope   scopeID
	key     Pos       // the key being decoded (for values that are absent)
	keyPath string    // its path, e.g. jobs.build.permissions
	job     *Job      // the job being decoded (nil: workflow level)
	steps   []string  // ids of the job's steps decoded so far
	pending []pending // expressions checked once their job is known
	// scopes overrides scopeContexts (action.yml: no secrets).
	scopes *[len(scopeContexts)][]string
}

// pending is an expression waiting for its scope's types.
type pending struct {
	node  *yaml.Node
	tmpl  *expr.Template
	scope scopeID
	job   *Job     // nil: workflow level
	steps []string // step ids visible to the expression
}

// Pos is the position of n.
func (d *Decoder) Pos(n *yaml.Node) Pos { return Pos{Line: n.Line, Col: n.Column} }

// Mapping calls fn for each key of a mapping node in document order. A
// non-mapping (other than an empty value) is an error; duplicate keys too.
func (d *Decoder) Mapping(n *yaml.Node, what string, fn func(key string, k, v *yaml.Node)) {
	n = deref(n)
	if n == nil || isNull(n) {
		return
	}
	if n.Kind != yaml.MappingNode {
		d.Errorf(d.Pos(n), "%s: want a mapping, got %s", what, kindName(n))
		return
	}
	seen := map[string]bool{}
	pairs := mergePairs(n)
	for i := 0; i+1 < len(pairs); i += 2 {
		k, v := pairs[i], deref(pairs[i+1])
		if seen[k.Value] {
			d.Errorf(d.Pos(k), "%s: duplicate key %q", what, k.Value)
			continue
		}
		seen[k.Value] = true
		fn(k.Value, k, v)
	}
}

// Sequence calls fn for each item; a lone scalar counts as a one-item list
// when single is true (GitHub allows `needs: a` and `runs-on: x`).
func (d *Decoder) Sequence(n *yaml.Node, what string, single bool, fn func(item *yaml.Node)) {
	n = deref(n)
	switch {
	case n == nil || isNull(n):
	case n.Kind == yaml.SequenceNode:
		for _, it := range n.Content {
			fn(deref(it))
		}
	case single && n.Kind == yaml.ScalarNode:
		fn(n)
	default:
		d.Errorf(d.Pos(n), "%s: want a list, got %s", what, kindName(n))
	}
}

// String decodes a scalar that may contain expressions (checked in the
// current scope).
func (d *Decoder) String(n *yaml.Node, what string) String {
	s, ok := d.scalar(n, what)
	if !ok {
		return s
	}
	s.Expr = d.template(n)
	return s
}

// Literal decodes a scalar where expressions are not allowed.
func (d *Decoder) Literal(n *yaml.Node, what string) String {
	s, ok := d.scalar(n, what)
	if ok && strings.Contains(s.Value, "${{") {
		d.Errorf(d.Pos(n), "%s: expressions are not allowed here", what)
	}
	return s
}

func (d *Decoder) scalar(n *yaml.Node, what string) (String, bool) {
	if n.Kind != yaml.ScalarNode {
		d.Errorf(d.Pos(n), "%s: want a string, got %s", what, kindName(n))
		return String{At: d.Pos(n)}, false
	}
	if isNull(n) {
		return String{At: d.Pos(n)}, false
	}
	return String{Value: n.Value, At: d.Pos(n)}, true
}

// Strings decodes a list of strings (or one string when single).
func (d *Decoder) Strings(n *yaml.Node, what string, single bool) []String {
	var out []String
	d.Sequence(n, what, single, func(it *yaml.Node) { out = append(out, d.String(it, what)) })
	return out
}

// StringMap decodes a mapping of strings.
func (d *Decoder) StringMap(n *yaml.Node, what string) map[string]String {
	out := map[string]String{}
	d.Mapping(n, what, func(k string, _, v *yaml.Node) { out[k] = d.String(v, what+"."+k) })
	return out
}

// Number decodes a number or an expression.
func (d *Decoder) Number(n *yaml.Node, what string) *Number {
	s := d.String(n, what)
	out := &Number{At: s.At, Expr: s.Expr}
	if s.Expr != nil && s.Expr.HasExpr() || n.Kind != yaml.ScalarNode {
		return out
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(s.Value), 64)
	if err != nil {
		d.Errorf(s.At, "%s: want a number, got %q", what, s.Value)
	}
	out.Value = f
	return out
}

// Bool decodes a boolean or an expression.
func (d *Decoder) Bool(n *yaml.Node, what string) *Bool {
	s := d.String(n, what)
	out := &Bool{At: s.At, Expr: s.Expr}
	if s.Expr != nil && s.Expr.HasExpr() || n.Kind != yaml.ScalarNode {
		return out
	}
	switch s.Value {
	case "true":
		out.Value = true
	case "false":
	default:
		d.Errorf(s.At, "%s: want true or false, got %q", what, s.Value)
	}
	return out
}

// Value decodes any node to a JSON-shaped value; strings with ${{ }} are
// checked as expressions in the current scope.
func (d *Decoder) Value(n *yaml.Node) any {
	n = deref(n)
	switch n.Kind {
	case yaml.SequenceNode:
		out := []any{}
		for _, it := range n.Content {
			out = append(out, d.Value(it))
		}
		return out
	case yaml.MappingNode:
		out := map[string]any{}
		d.Mapping(n, "value", func(k string, _, v *yaml.Node) { out[k] = d.Value(v) })
		return out
	}
	return d.scalarValue(n)
}

func (d *Decoder) scalarValue(n *yaml.Node) any {
	var v any
	if err := n.Decode(&v); err != nil {
		d.Errorf(d.Pos(n), "%v", err)
		return nil
	}
	if s, ok := v.(string); ok {
		d.template(n)
		return s
	}
	j, _ := expr.Normalize(v)
	return j
}

// template parses ${{ }} in a scalar and queues it for the type check.
func (d *Decoder) template(n *yaml.Node) *expr.Template {
	if !strings.Contains(n.Value, "${{") {
		return nil
	}
	t, err := expr.ParseTemplate(n.Value)
	if err != nil {
		e := err.(*expr.Error)
		d.Errorf(d.offsetPos(n, e.Pos), "expression: %s", e.Msg)
		return nil
	}
	d.pending = append(d.pending, pending{node: n, tmpl: t, scope: d.scope, job: d.job, steps: d.steps[:len(d.steps):len(d.steps)]})
	return t
}

// in runs fn with the scope set to sc.
func (d *Decoder) in(sc scopeID, fn func()) {
	old := d.scope
	d.scope = sc
	defer func() { d.scope = old }()
	fn()
}

// offsetPos maps a byte offset in a scalar's value to a source position.
// Single-line scalars and literal blocks are exact; others point at the
// scalar.
func (d *Decoder) offsetPos(n *yaml.Node, off int) Pos {
	before := n.Value[:off]
	nl := strings.Count(before, "\n")
	switch {
	case nl == 0 && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) == 0:
		q := 0
		if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0 {
			q = 1
		}
		return Pos{Line: n.Line, Col: n.Column + q + off}
	case n.Style&yaml.LiteralStyle != 0:
		line := n.Line + 1 + nl
		return Pos{Line: line, Col: d.indent(line) + off - strings.LastIndexByte(before, '\n')}
	}
	return d.Pos(n)
}

// indent is the number of leading spaces of a 1-based source line.
func (d *Decoder) indent(line int) int {
	if line < 1 || line > len(d.lines) {
		return 0
	}
	s := d.lines[line-1]
	return len(s) - len(strings.TrimLeft(s, " "))
}

// mergePairs returns a mapping's key/value nodes with YAML merge keys
// (`<<: *anchor` or a list of anchors) expanded; own keys win.
func mergePairs(n *yaml.Node) []*yaml.Node {
	var own, merged []*yaml.Node
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], deref(n.Content[i+1])
		if k.Tag != "!!merge" {
			own = append(own, k, n.Content[i+1])
			continue
		}
		srcs := []*yaml.Node{v}
		if v.Kind == yaml.SequenceNode {
			srcs = v.Content
		}
		for _, src := range srcs {
			if src = deref(src); src.Kind == yaml.MappingNode {
				merged = append(merged, mergePairs(src)...)
			}
		}
	}
	return append(own, dropKeys(merged, own)...)
}

// dropKeys removes from pairs the keys present in own.
func dropKeys(pairs, own []*yaml.Node) []*yaml.Node {
	has := map[string]bool{}
	for i := 0; i < len(own); i += 2 {
		has[own[i].Value] = true
	}
	var out []*yaml.Node
	for i := 0; i+1 < len(pairs); i += 2 {
		if !has[pairs[i].Value] {
			has[pairs[i].Value] = true
			out = append(out, pairs[i], pairs[i+1])
		}
	}
	return out
}

// deref follows YAML aliases (*name) to their anchors.
func deref(n *yaml.Node) *yaml.Node {
	for n != nil && n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	return n
}

func isNull(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

func kindName(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	case yaml.AliasNode:
		return "an alias"
	}
	return "a scalar"
}

// keys is a table of the keys a mapping accepts.
type keys[T any] map[string]func(d *Decoder, v *yaml.Node, into T)

// decodeKeys decodes a mapping through a key table; other keys are errors.
func decodeKeys[T any](d *Decoder, n *yaml.Node, what string, table keys[T], into T) {
	d.Mapping(n, what, func(k string, kn, v *yaml.Node) {
		fn, ok := table[k]
		if !ok {
			d.Errorf(d.Pos(kn), "%s: unknown key %q (known: %s)", what, k, strings.Join(sortedNames(table), ", "))
			return
		}
		d.key, d.keyPath = d.Pos(kn), what+"."+k
		fn(d, v, into)
	})
}

// ignored is a table entry for a GitHub key runbox accepts but does not
// act on: a warning, or an error in strict mode.
func ignored[T any](why string) func(*Decoder, *yaml.Node, T) {
	return func(d *Decoder, _ *yaml.Node, _ T) { d.ignoredf(d.key, "%s is ignored by runbox: %s", d.keyPath, why) }
}

func sortedNames[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
