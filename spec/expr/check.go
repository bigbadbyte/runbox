package expr

import (
	"sort"
	"strings"
)

// Scope is where an expression appears: the contexts it may use (nil: all
// registered), their types narrowed for this workflow (Types overrides the
// registered type), and whether status functions are allowed (`if`).
type Scope struct {
	Allowed []string
	Types   map[string]*Type
	Status  bool
}

func (s *Scope) context(name string) (*Type, bool) {
	name = strings.ToLower(name)
	if s != nil && s.Allowed != nil && !containsFold(s.Allowed, name) {
		return nil, false
	}
	if s != nil {
		if t, ok := s.Types[name]; ok {
			return t, true
		}
	}
	return ContextType(name)
}

func containsFold(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Check type-checks n in scope and returns its type and every error found.
func Check(n Node, scope *Scope) (*Type, []*Error) {
	c := &checker{scope: scope}
	t := c.check(n)
	sort.SliceStable(c.errs, func(i, j int) bool { return c.errs[i].Pos < c.errs[j].Pos })
	return t, c.errs
}

type checker struct {
	scope *Scope
	errs  []*Error
}

func (c *checker) fail(pos int, format string, a ...any) *Type {
	c.errs = append(c.errs, errAt(pos, format, a...))
	return Any
}

func (c *checker) check(n Node) *Type {
	switch n := n.(type) {
	case *Literal:
		return literalType(n.Val)
	case *Ident:
		return c.ident(n)
	case *Index:
		return c.index(n)
	case *Star:
		return c.star(n)
	case *Call:
		return c.call(n)
	case *Unary:
		c.check(n.X)
		return Bool
	case *Binary:
		return c.binary(n)
	}
	return c.fail(n.Pos(), "unknown node %T", n)
}

func literalType(v any) *Type {
	switch kindOf(v) {
	case KNull:
		return Null
	case KBool:
		return Bool
	case KNumber:
		return Number
	}
	return String
}

func (c *checker) ident(n *Ident) *Type {
	t, ok := c.scope.context(n.Name)
	if ok {
		return t
	}
	if _, known := ContextType(n.Name); known {
		return c.fail(n.At, "context %q is not available here (allowed: %s)", n.Name, strings.Join(c.scope.Allowed, ", "))
	}
	if _, isFn := LookupFunc(n.Name); isFn {
		return c.fail(n.At, "%s is a function: call it as %s()", n.Name, n.Name)
	}
	return c.fail(n.At, "unknown context %q (known: %s)", n.Name, strings.Join(Contexts(), ", "))
}

func (c *checker) index(n *Index) *Type {
	x := c.check(n.X)
	lit, isName := n.Key.(*Literal)
	if !isName || kindOf(lit.Val) != KString {
		c.check(n.Key)
		return dynamicIndex(x)
	}
	if x.Kind == KArray {
		return elementProperty(elemOf(x), lit.Val.(string))
	}
	t, msg := x.property(lit.Val.(string))
	if msg != "" {
		return c.fail(n.At, "%s %s", describeNode(n.X), msg)
	}
	return t
}

// elementProperty is list.name: after a filter (x.*.name) the property of
// every element.
func elementProperty(elem *Type, name string) *Type {
	t, msg := elem.property(name)
	if msg != "" {
		return ListOf(Any)
	}
	return ListOf(t)
}

func dynamicIndex(x *Type) *Type {
	switch x.Kind {
	case KArray:
		return elemOf(x)
	case KObject:
		if x.Open && len(x.Fields) == 0 {
			return elemOf(x)
		}
	}
	return Any
}

func (c *checker) star(n *Star) *Type {
	x := c.check(n.X)
	switch x.Kind {
	case KArray:
		return x
	case KObject:
		if len(x.Fields) == 0 {
			return ListOf(elemOf(x))
		}
	case KAny:
	default:
		return c.fail(n.At, "%s is a %s: \".*\" needs a list or object", describeNode(n.X), x.Kind)
	}
	return ListOf(Any)
}

func (c *checker) binary(n *Binary) *Type {
	l, r := c.check(n.L), c.check(n.R)
	if n.Op == OpAnd || n.Op == OpOr {
		if l.Kind == r.Kind && l.Kind < KArray {
			return l
		}
		return Any
	}
	if n.Op != OpEq && n.Op != OpNe {
		for _, side := range []struct {
			t *Type
			n Node
		}{{l, n.L}, {r, n.R}} {
			if side.t.Kind >= KArray {
				c.fail(Start(side.n), "%s is a %s: %s compares numbers or strings", describeNode(side.n), side.t, n.Op)
			}
		}
	}
	return Bool
}

func (c *checker) call(n *Call) *Type {
	f, ok := LookupFunc(n.Name)
	for _, a := range n.Args {
		c.check(a)
	}
	if !ok {
		return c.fail(n.At, "unknown function %s (known: %s)", n.Name, strings.Join(Funcs(), ", "))
	}
	if !f.arity(len(n.Args)) {
		return c.fail(n.At, "%s takes %s, got %d", f.Name, arityText(f), len(n.Args))
	}
	if f.Status && (c.scope == nil || !c.scope.Status) {
		return c.fail(n.At, "%s() is only allowed in \"if\"", f.Name)
	}
	c.argKinds(f, n)
	return f.Result
}

func (c *checker) argKinds(f Func, n *Call) {
	for i, a := range n.Args {
		want := f.param(i)
		lit, ok := a.(*Literal)
		if want == KAny || !ok {
			continue
		}
		if got := kindOf(lit.Val); got != want {
			c.fail(a.Pos(), "%s argument %d: want a %s, got a %s", f.Name, i+1, want, got)
		}
	}
}

func arityText(f Func) string {
	switch {
	case f.Variadic:
		return "at least " + itoa(f.MinArgs) + " arguments"
	case f.MinArgs == len(f.Params):
		return itoa(f.MinArgs) + " arguments"
	}
	return itoa(f.MinArgs) + " to " + itoa(len(f.Params)) + " arguments"
}

func itoa(n int) string { return formatNumber(float64(n)) }

// describeNode names a node for messages: a context path or "expression".
func describeNode(n Node) string {
	switch n := n.(type) {
	case *Ident:
		return n.Name
	case *Index:
		if k, ok := n.Key.(*Literal); ok && kindOf(k.Val) == KString {
			return describeNode(n.X) + "." + k.Val.(string)
		}
		return describeNode(n.X) + "[...]"
	case *Star:
		return describeNode(n.X) + ".*"
	case *Call:
		return n.Name + "()"
	}
	return "the expression"
}

// Start is the offset of n's leftmost character (Pos of a.b is b's).
func Start(n Node) int {
	switch n := n.(type) {
	case *Index:
		return Start(n.X)
	case *Star:
		return Start(n.X)
	case *Binary:
		return Start(n.L)
	}
	return n.Pos()
}
