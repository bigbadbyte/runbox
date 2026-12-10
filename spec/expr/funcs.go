package expr

import (
	"strings"
	"sync"
)

// Env is what evaluation sees: context values, the job status for the
// status functions, and host hooks.
type Env struct {
	Contexts map[string]any // JSON-shaped values (Normalize)
	// Status is the job's state so far: "" or "success", "failure",
	// "cancelled".
	Status string
	// HashFiles hashes the files matching the patterns (hashFiles); nil: an error.
	HashFiles func(patterns []string) (string, error)
}

// Func is an expression function. Name is matched case-insensitively.
type Func struct {
	Name string
	// Params are the parameter kinds (KAny: anything). With Variadic, the
	// last one repeats. MinArgs is the number of required arguments.
	Params   []Kind
	MinArgs  int
	Variadic bool
	Result   *Type
	// Status marks success(), failure(), always() and cancelled(): allowed
	// only where a Scope says so (`if`).
	Status bool
	Call   func(env *Env, args []any) (any, error)
}

var (
	fnMu  sync.RWMutex
	funcs = map[string]Func{}
)

// RegisterFunc adds a function. Duplicate names panic.
func RegisterFunc(f Func) {
	fnMu.Lock()
	defer fnMu.Unlock()
	k := strings.ToLower(f.Name)
	if _, dup := funcs[k]; dup {
		panic("expr: duplicate function " + f.Name)
	}
	funcs[k] = f
}

// LookupFunc returns a registered function.
func LookupFunc(name string) (Func, bool) {
	fnMu.RLock()
	defer fnMu.RUnlock()
	f, ok := funcs[strings.ToLower(name)]
	return f, ok
}

// Funcs returns the registered function names (lower case), sorted.
func Funcs() []string {
	fnMu.RLock()
	defer fnMu.RUnlock()
	return sortedKeys(funcs)
}

// arity checks n arguments against f.
func (f Func) arity(n int) bool {
	if n < f.MinArgs {
		return false
	}
	return f.Variadic || n <= len(f.Params)
}

// param is the kind of argument i.
func (f Func) param(i int) Kind {
	if i >= len(f.Params) {
		return f.Params[len(f.Params)-1]
	}
	return f.Params[i]
}
