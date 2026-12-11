package actions

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Dir serves actions from a local tree: <Root>/<owner>/<repo>@<version>,
// e.g. testdata/actions/actions/checkout@v4/action.yml. For tests and
// offline mirrors; it never fetches.
type Dir struct{ Root string }

// Fetch implements Source.
func (d Dir) Fetch(_ context.Context, r Ref) (Fetched, error) {
	repo := filepath.Join(d.Root, r.Owner, r.Repo+"@"+r.Version)
	if fi, err := os.Stat(repo); err != nil || !fi.IsDir() {
		return Fetched{}, fmt.Errorf("%w: %s in %s", ErrNotFound, r, d.Root)
	}
	return Fetched{Dir: filepath.Join(repo, filepath.FromSlash(r.Path))}, nil
}
