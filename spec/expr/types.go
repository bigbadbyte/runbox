package expr

import (
	"fmt"
	"strings"
	"sync"
)

// Type is a static type for the checker. Objects list their known
// properties (Fields); an Open object also has other properties of type
// Elem. Lists have elements of type Elem. nil Elem means Any.
type Type struct {
	Kind   Kind
	Fields map[string]*Type
	Open   bool
	Elem   *Type
}

// Common types.
var (
	Any    = &Type{Kind: KAny}
	String = &Type{Kind: KString}
	Number = &Type{Kind: KNumber}
	Bool   = &Type{Kind: KBool}
	Null   = &Type{Kind: KNull}
)

// ListOf is a list of elem.
func ListOf(elem *Type) *Type { return &Type{Kind: KArray, Elem: elem} }

// MapOf is an object with any keys of type elem.
func MapOf(elem *Type) *Type { return &Type{Kind: KObject, Open: true, Elem: elem} }

// ObjectOf is a closed object with exactly these properties.
func ObjectOf(fields map[string]*Type) *Type { return &Type{Kind: KObject, Fields: fields} }

func (t *Type) String() string {
	switch t.Kind {
	case KArray:
		return "list of " + elemOf(t).String()
	case KObject:
		if t.Open && len(t.Fields) == 0 {
			return "map of " + elemOf(t).String()
		}
		return "object"
	}
	return t.Kind.String()
}

func elemOf(t *Type) *Type {
	if t.Elem == nil {
		return Any
	}
	return t.Elem
}

// property is t.name: the property's type, or an error message.
func (t *Type) property(name string) (*Type, string) {
	switch t.Kind {
	case KAny:
		return Any, ""
	case KObject:
		for k, f := range t.Fields {
			if strings.EqualFold(k, name) {
				return f, ""
			}
		}
		if t.Open {
			return elemOf(t), ""
		}
		return nil, fmt.Sprintf("has no property %q (known: %s)", name, strings.Join(sortedKeys(t.Fields), ", "))
	}
	return nil, "is a " + t.Kind.String() + ", it has no properties"
}

// Contexts: the registered expression contexts with their default types.
// A workflow narrows them (its matrix, steps and needs) through a Scope.
var (
	ctxMu    sync.RWMutex
	contexts = map[string]*Type{}
)

// RegisterContext adds a context (lower-case name). Duplicates panic.
func RegisterContext(name string, t *Type) {
	ctxMu.Lock()
	defer ctxMu.Unlock()
	name = strings.ToLower(name)
	if _, dup := contexts[name]; dup {
		panic("expr: duplicate context " + name)
	}
	contexts[name] = t
}

// ContextType returns a registered context's default type.
func ContextType(name string) (*Type, bool) {
	ctxMu.RLock()
	defer ctxMu.RUnlock()
	t, ok := contexts[strings.ToLower(name)]
	return t, ok
}

// Contexts returns the registered context names, sorted.
func Contexts() []string {
	ctxMu.RLock()
	defer ctxMu.RUnlock()
	return sortedKeys(contexts)
}

func init() {
	strs := MapOf(String)
	for name, t := range map[string]*Type{
		"github": MapOf(Any), "runbox": MapOf(Any), "env": strs, "vars": strs, "secrets": strs,
		"inputs": MapOf(Any), "needs": MapOf(ObjectOf(map[string]*Type{"outputs": strs, "result": String})),
		"matrix": MapOf(Any), "strategy": MapOf(Any), "job": MapOf(Any), "runner": MapOf(Any),
		"steps": MapOf(ObjectOf(map[string]*Type{"outputs": strs, "outcome": String, "conclusion": String})),
	} {
		RegisterContext(name, t)
	}
}
