package store

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// put writes r to dir/name once: a temp file, then a hard link (atomic; an
// existing name is ErrExists). Files are 0600.
func put(dir, name string, r io.Reader) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), filepath.Join(dir, name)); err != nil {
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %s", ErrExists, name)
		}
		return err
	}
	return nil
}

// open opens dir/name, mapping a missing file to ErrNotFound.
func open(dir, name string) (io.ReadCloser, error) {
	f, err := os.Open(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}
	return f, err
}

// CacheDir is the local Caches: one file per key under Dir, named by the
// key in hex (keys may hold any character).
type CacheDir struct{ Dir string }

func (c CacheDir) Save(_ context.Context, key string, r io.Reader) error {
	if key == "" {
		return errors.New("store: empty cache key")
	}
	return put(c.Dir, hex.EncodeToString([]byte(key)), r)
}

func (c CacheDir) Restore(_ context.Context, key string, restoreKeys []string) (io.ReadCloser, string, error) {
	if rc, err := open(c.Dir, hex.EncodeToString([]byte(key))); !errors.Is(err, ErrNotFound) {
		return rc, key, err
	}
	entries, err := c.entries()
	if err != nil {
		return nil, "", err
	}
	for _, p := range restoreKeys {
		for _, e := range entries {
			if strings.HasPrefix(e.key, p) {
				rc, err := open(c.Dir, e.file)
				return rc, e.key, err
			}
		}
	}
	return nil, "", ErrNotFound
}

type cacheEntry struct {
	key, file string
	mod       int64
}

// entries are the saved keys, newest first.
func (c CacheDir) entries() ([]cacheEntry, error) {
	des, err := os.ReadDir(c.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []cacheEntry
	for _, de := range des {
		k, err := hex.DecodeString(de.Name())
		info, ierr := de.Info()
		if err != nil || ierr != nil || !de.Type().IsRegular() {
			continue // temp files and strangers
		}
		out = append(out, cacheEntry{string(k), de.Name(), info.ModTime().UnixNano()})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].mod > out[j].mod })
	return out, nil
}

// ArtifactDir is the local Artifacts: Dir/<run>/<name>.
type ArtifactDir struct{ Dir string }

func (a ArtifactDir) Put(_ context.Context, run, name string, r io.Reader) error {
	if err := validNames(run, name); err != nil {
		return err
	}
	return put(filepath.Join(a.Dir, run), name, r)
}

func (a ArtifactDir) Get(_ context.Context, run, name string) (io.ReadCloser, error) {
	if err := validNames(run, name); err != nil {
		return nil, err
	}
	return open(filepath.Join(a.Dir, run), name)
}

func (a ArtifactDir) List(_ context.Context, run string) ([]string, error) {
	if err := validName("run", run); err != nil {
		return nil, err
	}
	des, err := os.ReadDir(filepath.Join(a.Dir, run))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, de := range des {
		if de.Type().IsRegular() && !strings.HasPrefix(de.Name(), ".tmp-") {
			out = append(out, de.Name())
		}
	}
	return out, nil
}

func validNames(run, name string) error {
	if err := validName("run", run); err != nil {
		return err
	}
	if strings.HasPrefix(name, ".tmp-") {
		return fmt.Errorf("%w artifact %s", ErrName, quote(name))
	}
	return validName("artifact", name)
}
