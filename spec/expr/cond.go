package expr

// UsesStatus reports whether n calls a status function (success(),
// failure(), always(), cancelled(), or any function registered with Status).
// GitHub puts an implicit success() && in front of an `if:` without one.
func UsesStatus(n Node) bool {
	switch x := n.(type) {
	case *Call:
		if f, ok := LookupFunc(x.Name); ok && f.Status {
			return true
		}
		return anyUsesStatus(x.Args)
	case *Index:
		return UsesStatus(x.X) || UsesStatus(x.Key)
	case *Star:
		return UsesStatus(x.X)
	case *Unary:
		return UsesStatus(x.X)
	case *Binary:
		return UsesStatus(x.L) || UsesStatus(x.R)
	}
	return false
}

func anyUsesStatus(ns []Node) bool {
	for _, n := range ns {
		if UsesStatus(n) {
			return true
		}
	}
	return false
}

// TemplateUsesStatus is UsesStatus over every expression of t.
func TemplateUsesStatus(t *Template) bool {
	for _, p := range t.Parts {
		if p.Expr != nil && UsesStatus(p.Expr) {
			return true
		}
	}
	return false
}

// Condition evaluates an `if:` as GitHub does: a nil template means
// success(); a template without a status function means
// success() && (template). The result is the value's truthiness.
func Condition(t *Template, env *Env) (bool, error) {
	ok := env == nil || env.Status == "" || env.Status == "success"
	if t == nil {
		return ok, nil
	}
	if !TemplateUsesStatus(t) && !ok {
		return false, nil
	}
	v, err := EvalTemplate(t, env)
	if err != nil {
		return false, err
	}
	return Truthy(v), nil
}
