package expr

import "strings"

// Template is a string with embedded ${{ }} expressions, as a YAML value.
type Template struct {
	Parts []Part
}

// Part is literal text or an expression. Pos is the byte offset in the
// template of the text, or of the expression's first character.
type Part struct {
	Text string
	Expr Node
	Src  string // the expression's source
	Pos  int
}

// IsExpr: the whole template is one ${{ }} (its value keeps its type).
func (t *Template) IsExpr() bool { return len(t.Parts) == 1 && t.Parts[0].Expr != nil }

// HasExpr: the template contains at least one expression.
func (t *Template) HasExpr() bool {
	for _, p := range t.Parts {
		if p.Expr != nil {
			return true
		}
	}
	return false
}

// ParseTemplate splits s at ${{ }}. Errors carry offsets into s.
func ParseTemplate(s string) (*Template, error) {
	t := &Template{}
	for i := 0; i < len(s); {
		open := strings.Index(s[i:], "${{")
		if open < 0 {
			t.Parts = append(t.Parts, Part{Text: s[i:], Pos: i})
			break
		}
		if open > 0 {
			t.Parts = append(t.Parts, Part{Text: s[i : i+open], Pos: i})
		}
		start := i + open + 3
		end := closing(s, start)
		if end < 0 {
			return nil, errAt(i+open, "unterminated \"${{\"")
		}
		src := s[start:end]
		n, err := Parse(src)
		if err != nil {
			e := err.(*Error)
			return nil, errAt(start+e.Pos, "%s", e.Msg)
		}
		t.Parts = append(t.Parts, Part{Expr: n, Src: strings.TrimSpace(src), Pos: start})
		i = end + 2
	}
	return t, nil
}

// closing finds the "}}" ending an expression that starts at i, skipping
// string literals.
func closing(s string, i int) int {
	for in := false; i < len(s); i++ {
		switch {
		case s[i] == '\'':
			in = !in
		case !in && strings.HasPrefix(s[i:], "}}"):
			return i
		}
	}
	return -1
}

// CheckTemplate type-checks every expression; offsets are into the template.
func CheckTemplate(t *Template, scope *Scope) (*Type, []*Error) {
	var errs []*Error
	typ := String
	for _, p := range t.Parts {
		if p.Expr == nil {
			continue
		}
		pt, es := Check(p.Expr, scope)
		for _, e := range es {
			errs = append(errs, errAt(p.Pos+e.Pos, "%s", e.Msg))
		}
		if t.IsExpr() {
			typ = pt
		}
	}
	return typ, errs
}

// EvalTemplate evaluates t: a lone expression keeps its value; otherwise
// the parts are joined as strings.
func EvalTemplate(t *Template, env *Env) (any, error) {
	if t.IsExpr() {
		return Eval(t.Parts[0].Expr, env)
	}
	var b strings.Builder
	for _, p := range t.Parts {
		if p.Expr == nil {
			b.WriteString(p.Text)
			continue
		}
		v, err := Eval(p.Expr, env)
		if err != nil {
			return nil, err
		}
		b.WriteString(ToString(v))
	}
	return b.String(), nil
}
