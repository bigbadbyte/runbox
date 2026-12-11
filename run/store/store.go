// Package store holds the CacheStore and ArtifactStore ports of a run
// (RFC 004 design 4) with local defaults on disk. Entries are opaque byte
// streams (a runner packs paths, e.g. as tar, and unpacks them); the stores
// only keep and find them. RFC 005 adds remote stores behind the same ports.
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrNotFound: no entry matches.
var ErrNotFound = errors.New("store: not found")

// ErrExists: the entry is already there (cache keys and artifact names are
// written once, as on GitHub).
var ErrExists = errors.New("store: already exists")

// ErrName: a run, key or artifact name can't be stored (empty, too long,
// or holding a path separator).
var ErrName = errors.New("store: bad")

// Caches keep job caches by key (the `caches:` key of a job).
type Caches interface {
	// Restore opens the entry of key, else the newest whose key starts with
	// one of restoreKeys (tried in order). It returns the key it matched.
	Restore(ctx context.Context, key string, restoreKeys []string) (io.ReadCloser, string, error)
	// Save stores r under key; ErrExists if key is taken.
	Save(ctx context.Context, key string, r io.Reader) error
}

// Artifacts keep a run's named artifacts.
type Artifacts interface {
	Put(ctx context.Context, run, name string, r io.Reader) error
	Get(ctx context.Context, run, name string) (io.ReadCloser, error)
	List(ctx context.Context, run string) ([]string, error)
}

// validName refuses names that could leave the store's directory.
func validName(what, s string) error {
	if s == "" || len(s) > 512 || strings.ContainsAny(s, "/\\\x00") || s == "." || s == ".." {
		return fmt.Errorf("%w %s %s", ErrName, what, quote(s))
	}
	return nil
}

func quote(s string) string {
	if len(s) > 40 {
		s = s[:40] + "…"
	}
	return `"` + s + `"`
}
