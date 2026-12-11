// Package actions finds GitHub actions for the agent (RFC 006): a step's
// `uses: owner/repo[/path]@ref` is a Ref; a Source fetches it into a
// directory that holds its action.yml. Git fetches from a forge into a
// cache keyed by the resolved commit; Dir serves a local tree (tests, an
// offline mirror). Adding a source is a new Source implementation.
package actions

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/spec"
)

// ErrNotFound: the source has no such action or ref.
var ErrNotFound = errors.New("actions: not found")

// Ref is a remote action: owner/repo, a path in the repository (may be
// empty) and the version (a tag, branch or commit).
type Ref struct {
	Owner, Repo, Path, Version string
}

var refRE = regexp.MustCompile(`^([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)(/[^@]+)?@([^@\s]+)$`)

// ParseRef reads `owner/repo[/path]@version`.
func ParseRef(uses string) (Ref, error) {
	m := refRE.FindStringSubmatch(uses)
	if m == nil {
		return Ref{}, fmt.Errorf("actions: %q is not owner/repo[/path]@ref", uses)
	}
	p := strings.Trim(m[3], "/")
	if p != "" && (path.Clean(p) != p || strings.HasPrefix(p, "..")) {
		return Ref{}, fmt.Errorf("actions: %q: bad path %q", uses, p)
	}
	return Ref{Owner: m[1], Repo: m[2], Path: p, Version: m[4]}, nil
}

// Repository is owner/repo.
func (r Ref) Repository() string { return r.Owner + "/" + r.Repo }

func (r Ref) String() string {
	s := r.Repository()
	if r.Path != "" {
		s += "/" + r.Path
	}
	return s + "@" + r.Version
}

// Fetched is a fetched action: Dir holds its action.yml (the repository's
// Path); Commit is the version it resolved to ("" if the source can't
// tell).
type Fetched struct {
	Dir, Commit string
}

// Source fetches actions.
type Source interface {
	Fetch(ctx context.Context, r Ref) (Fetched, error)
}

// Memo fetches each ref once (one job's steps share it).
type Memo struct {
	Source Source
	mu     sync.Mutex
	got    map[Ref]Fetched
}

// Fetch implements Source.
func (m *Memo) Fetch(ctx context.Context, r Ref) (Fetched, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if f, ok := m.got[r]; ok {
		return f, nil
	}
	f, err := m.Source.Fetch(ctx, r)
	if err != nil {
		return f, err
	}
	if m.got == nil {
		m.got = map[Ref]Fetched{}
	}
	m.got[r] = f
	return f, nil
}

// MetadataFiles are the names an action's metadata may have, in order.
var MetadataFiles = []string{"action.yml", "action.yaml"}

// Load reads and parses the action in dir; read reads a file (the
// agent's host). Diagnostic warnings are returned for the step's log.
func Load(read func(string) ([]byte, error), dir string) (*spec.Action, spec.Diagnostics, error) {
	var errs []error
	for _, name := range MetadataFiles {
		p := path.Join(dir, name)
		src, err := read(p)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		a, ds := spec.ParseAction(p, src)
		if ds.HasErrors() {
			return nil, ds, fmt.Errorf("actions: %s:\n%s", p, ds.Errors())
		}
		return a, ds, nil
	}
	return nil, nil, fmt.Errorf("actions: no %s in %s: %w", strings.Join(MetadataFiles, " or "), dir, errors.Join(errs...))
}
