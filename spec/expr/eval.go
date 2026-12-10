package expr

// Eval evaluates n. && and || short-circuit and return an operand (as in
// GitHub: `a || 'default'`). Unknown contexts are null.
func Eval(n Node, env *Env) (any, error) {
	v, err := eval(n, env)
	return plain(v), err
}

func eval(n Node, env *Env) (any, error) {
	switch n := n.(type) {
	case *Literal:
		return n.Val, nil
	case *Ident:
		return lookupContext(env, n.Name), nil
	case *Index:
		return evalIndex(n, env)
	case *Star:
		x, err := eval(n.X, env)
		return star(x), err
	case *Call:
		return evalCall(n, env)
	case *Unary:
		x, err := eval(n.X, env)
		return !Truthy(x), err
	case *Binary:
		return evalBinary(n, env)
	}
	return nil, errAt(n.Pos(), "unknown node %T", n)
}

func lookupContext(env *Env, name string) any {
	if env == nil || env.Contexts == nil {
		return nil
	}
	return lookup(env.Contexts, name)
}

func evalIndex(n *Index, env *Env) (any, error) {
	x, err := eval(n.X, env)
	if err != nil {
		return nil, err
	}
	k, err := eval(n.Key, env)
	if err != nil {
		return nil, err
	}
	return index(x, k), nil
}

func evalBinary(n *Binary, env *Env) (any, error) {
	l, err := eval(n.L, env)
	if err != nil {
		return nil, err
	}
	switch {
	case n.Op == OpAnd && !Truthy(l), n.Op == OpOr && Truthy(l):
		return l, nil
	}
	r, err := eval(n.R, env)
	if err != nil {
		return nil, err
	}
	switch n.Op {
	case OpAnd, OpOr:
		return r, nil
	case OpEq:
		return Equal(l, r), nil
	case OpNe:
		return !Equal(l, r), nil
	}
	return compare(n.Op, l, r), nil
}

func evalCall(n *Call, env *Env) (any, error) {
	f, ok := LookupFunc(n.Name)
	if !ok {
		return nil, errAt(n.At, "unknown function %s", n.Name)
	}
	if !f.arity(len(n.Args)) {
		return nil, errAt(n.At, "%s: wrong number of arguments (%d)", f.Name, len(n.Args))
	}
	args := make([]any, len(n.Args))
	for i, a := range n.Args {
		v, err := eval(a, env)
		if err != nil {
			return nil, err
		}
		args[i] = v
	}
	if env == nil {
		env = &Env{}
	}
	v, err := f.Call(env, args)
	if err != nil {
		return nil, errAt(n.At, "%v", err)
	}
	return v, nil
}
