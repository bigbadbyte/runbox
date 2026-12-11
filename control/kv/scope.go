package kv

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Scope is a layer of values narrower than the global one (RFC 009 slice
// 7, QUESTIONS.md Q35): a workflow's or an environment's. A run reads the
// global values with its scopes' values on top (the narrower wins).
type Scope struct {
	Kind string // e.g. KindWorkflow
	Name string // e.g. the workflow's name
}

// KindWorkflow scopes values to the runs of one workflow (store.Run.Workflow).
const KindWorkflow = "workflow"

// KindEnvironment scopes values to the jobs of one deployment environment
// (jobs.<id>.environment, RFC 007); they apply over the workflow's.
const KindEnvironment = "environment"

// kinds are the scope kinds a Layered store accepts.
var kinds = map[string]bool{KindWorkflow: true, KindEnvironment: true}

// ErrScope: an unknown scope kind, or a name that can't name a scope.
var ErrScope = errors.New("kv: a scope is a known kind and a name of letters, digits, '.', '_' or '-'")

var scopeName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)

// CheckScope refuses unknown kinds and names unsafe in a path or URL.
func CheckScope(sc Scope) error {
	if !kinds[sc.Kind] || !scopeName.MatchString(sc.Name) {
		return fmt.Errorf("%w: %s %q", ErrScope, sc.Kind, sc.Name)
	}
	return nil
}

func (sc Scope) String() string { return sc.Kind + "." + sc.Name }

// ParseScope reads "kind:name" (e.g. workflow:ci).
func ParseScope(s string) (Scope, error) {
	kind, name, _ := strings.Cut(s, ":")
	sc := Scope{Kind: kind, Name: name}
	return sc, CheckScope(sc)
}

// ErrNoScopes: the store keeps global values only.
var ErrNoScopes = errors.New("kv: this store has no scopes")

// In is st's store for sc: st itself for the zero Scope.
func In(st Store, sc Scope) (Store, error) {
	if sc == (Scope{}) {
		return st, nil
	}
	layered, ok := st.(Scopes)
	if !ok {
		return nil, ErrNoScopes
	}
	return layered.In(sc)
}

// Scopes is a Store that also keeps values per scope.
type Scopes interface {
	Store
	// In is the store of one scope.
	In(sc Scope) (Store, error)
}

// Layered is Scopes made of a global Store and one Store per scope,
// opened on first use by Open (nil: in memory).
type Layered struct {
	Store
	Open func(Scope) Store

	mu     sync.Mutex
	scopes map[Scope]Store
}

// In returns sc's store (one per scope, kept).
func (l *Layered) In(sc Scope) (Store, error) {
	if err := CheckScope(sc); err != nil {
		return nil, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if st, ok := l.scopes[sc]; ok {
		return st, nil
	}
	if l.scopes == nil {
		l.scopes = map[Scope]Store{}
	}
	var st Store = &Memory{}
	if l.Open != nil {
		st = l.Open(sc)
	}
	l.scopes[sc] = st
	return st, nil
}

// FileScopes opens a scope's File beside the global one: <path>.<kind>.<name>
// (e.g. secrets.db.workflow.ci), sealed with key if there is one.
func FileScopes(path string, key []byte) *Layered {
	return &Layered{Store: &File{Path: path, Key: key}, Open: func(sc Scope) Store {
		return &File{Path: path + "." + sc.String(), Key: key}
	}}
}

// Merged reads names (nil: all) from st and then from each of scopes, a
// later layer's value replacing an earlier one's. A store without scopes
// gives its own values only.
func Merged(ctx context.Context, st Store, names []string, scopes ...Scope) (map[string]string, error) {
	out, err := st.Get(ctx, names)
	if err != nil {
		return nil, err
	}
	layered, ok := st.(Scopes)
	if !ok {
		return out, nil
	}
	for _, sc := range scopes {
		in, err := layered.In(sc)
		if err != nil {
			return nil, err
		}
		vals, err := in.Get(ctx, names)
		if err != nil {
			return nil, err
		}
		for k, v := range vals {
			out[k] = v
		}
	}
	return out, nil
}
