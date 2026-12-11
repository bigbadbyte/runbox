package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// fakeCaches is an in-memory Transfers: entries by key, in save order.
type fakeCaches struct {
	keys     []string
	paths    map[string][]string
	restores []string // "key|restoreKeys|paths" per call
	err      error    // every call fails with it
	saveErr  error
	noCaches bool // Has(StoreCaches) is false
	arts     *fakeArtifacts
}

// fakeArtifacts keeps artifacts as their root and files; gets are
// "name>dir" in call order.
type fakeArtifacts struct {
	names []string
	files map[string][]string
	gets  []string
	err   error
}

func (c *fakeCaches) Has(store string) bool {
	return store == StoreCaches && !c.noCaches || store == StoreArtifacts && c.arts != nil
}

func (c *fakeCaches) PutArtifact(_ context.Context, name, root string, files []string) error {
	a := c.arts
	if a.err != nil {
		return a.err
	}
	if _, ok := a.files[name]; ok {
		return ErrArtifactExists
	}
	a.names = append(a.names, name)
	a.files[name] = append([]string{root}, files...)
	return nil
}

func (c *fakeCaches) GetArtifact(_ context.Context, name, dir string) error {
	a := c.arts
	if a.err != nil {
		return a.err
	}
	if _, ok := a.files[name]; !ok {
		return ErrArtifactNotFound
	}
	a.gets = append(a.gets, name+">"+dir)
	return nil
}

func (c *fakeCaches) ListArtifacts(context.Context) ([]string, error) {
	return c.arts.names, c.arts.err
}

func newCaches(keys ...string) *fakeCaches {
	c := &fakeCaches{paths: map[string][]string{}}
	for _, k := range keys {
		c.keys = append(c.keys, k)
	}
	return c
}

func (c *fakeCaches) RestoreCache(_ context.Context, key string, restoreKeys, paths []string) (string, error) {
	c.restores = append(c.restores, key+"|"+strings.Join(restoreKeys, ",")+"|"+strings.Join(paths, ","))
	if c.err != nil {
		return "", c.err
	}
	for _, k := range c.keys {
		if k == key {
			return k, nil
		}
	}
	for _, p := range restoreKeys {
		for i := len(c.keys) - 1; i >= 0; i-- {
			if strings.HasPrefix(c.keys[i], p) {
				return c.keys[i], nil
			}
		}
	}
	return "", nil
}

func (c *fakeCaches) SaveCache(_ context.Context, key string, paths []string) error {
	switch {
	case c.err != nil:
		return c.err
	case c.saveErr != nil:
		return c.saveErr
	}
	for _, k := range c.keys {
		if k == key {
			return ErrCacheExists
		}
	}
	c.keys = append(c.keys, key)
	c.paths[key] = paths
	return nil
}

const cachesJob = `on: push
jobs:
  a:
    runs-on: x
    caches:
      - key: go-${{ github.ref }}
        paths: [~/go/pkg, build, /abs]
        restore-keys: [go-, ""]
    steps:
      - run: step
`

func cacheRun(t *testing.T, src string, c *fakeCaches, scripts map[string]script) (Result, *recorder) {
	t.Helper()
	h := newHost()
	h.scripts = scripts
	if h.scripts == nil {
		h.scripts = map[string]script{"step": exit(0)}
	}
	cfg := Config{BaseEnv: map[string]string{"HOME": "/home/u"}}
	if c != nil {
		cfg.Transfers = c
	}
	return runWorkflow(t, context.Background(), src, h, cfg)
}

func TestJobCaches(t *testing.T) {
	for name, tc := range map[string]struct {
		have      []string
		log, save string
	}{
		"miss":        {nil, "Cache not found for input keys: go-main, go-", "Cache saved with key: go-main"},
		"restore key": {[]string{"go-old"}, "Cache restored from key: go-old", "Cache saved with key: go-main"},
		"hit":         {[]string{"go-main"}, "Cache restored from key: go-main", "Cache hit occurred on the primary key go-main, not saving cache."},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCaches(tc.have...)
			res, rec := cacheRun(t, cachesJob, c, nil)
			logs := rec.logs(0)
			if res.Conclusion != Success || !strings.Contains(logs, tc.log) || !strings.Contains(logs, tc.save) {
				t.Fatalf("%+v\n%s", res, logs)
			}
			if c.restores[0] != "go-main|go-|/home/u/go/pkg,/w/build,/abs" {
				t.Fatal(c.restores)
			}
		})
	}
}

func TestJobCachesNotSavedOnFailure(t *testing.T) {
	c := newCaches()
	res, _ := cacheRun(t, cachesJob, c, map[string]script{"step": exit(1)})
	if res.Conclusion != Failure || len(c.keys) != 0 {
		t.Fatal(res, c.keys)
	}
}

func TestJobCachesWarnings(t *testing.T) {
	for name, c := range map[string]*fakeCaches{
		"store down": {paths: map[string][]string{}, err: errBoom},
		"empty":      {paths: map[string][]string{}, saveErr: ErrCacheEmpty},
		"exists":     {paths: map[string][]string{}, saveErr: ErrCacheExists},
	} {
		res, rec := cacheRun(t, cachesJob, c, nil)
		if res.Conclusion != Success || annots(rec)+rec.logs(0) == "" {
			t.Fatal(name, res)
		}
	}
}

func TestJobCachesErrors(t *testing.T) {
	for name, c := range map[string]struct {
		src    string
		caches *fakeCaches
		want   string
	}{
		"no store":    {cachesJob, nil, "no cache store"},
		"bad key":     {strings.Replace(cachesJob, "go-${{ github.ref }}", "${{ fromJSON('{') }}", 1), newCaches(), "caches[0]"},
		"empty key":   {strings.Replace(cachesJob, "go-${{ github.ref }}", "${{ github.none }}", 1), newCaches(), "needs a key"},
		"bad path":    {strings.Replace(cachesJob, "/abs", "\"${{ fromJSON('{') }}\"", 1), newCaches(), "caches[0]"},
		"pattern":     {strings.Replace(cachesJob, "/abs", "'*.o'", 1), newCaches(), "patterns"},
		"bad restore": {strings.Replace(cachesJob, "[go-, \"\"]", "[\"${{ fromJSON('{') }}\"]", 1), newCaches(), "caches[0]"},
	} {
		res, rec := cacheRun(t, c.src, c.caches, nil)
		if res.Conclusion != Failure || !strings.Contains(annots(rec), c.want) {
			t.Fatal(name, res, annots(rec))
		}
	}
}

func TestCachePathsNoHome(t *testing.T) {
	j := newJobRun(Config{Workdir: "/w"}, Request{})
	if _, err := j.cachePaths([]string{"~/x"}); err == nil || !strings.Contains(err.Error(), "HOME") {
		t.Fatal(err)
	}
	j.env["HOME"] = "/h"
	if p, err := j.cachePaths([]string{"~", "!x"}); err == nil {
		t.Fatal(p)
	}
}

func TestHashFilesInJob(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(ws+"/go.sum", []byte("a"), 0o644); err != nil {
		t.Fatal(err)
	}
	src := `on: push
jobs:
  a:
    runs-on: x
    caches:
      - key: go-${{ hashFiles('**/go.sum') }}
        paths: [x]
    steps:
      - run: step
`
	c := newCaches()
	h := newHost()
	h.scripts = map[string]script{"step": exit(0)}
	res, _ := runWorkflow(t, context.Background(), src, h, Config{Workdir: ws, Transfers: c})
	one := sha256.Sum256([]byte("a"))
	all := sha256.Sum256(one[:])
	if res.Conclusion != Success || len(c.keys) != 1 || c.keys[0] != "go-"+hex.EncodeToString(all[:]) {
		t.Fatal(res, c.keys)
	}
}
