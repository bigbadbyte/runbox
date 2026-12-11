package agent

import (
	"context"
	"strings"
	"testing"
)

func cacheStepJob(with string, after string) string {
	return `on: push
jobs:
  a:
    runs-on: x
    outputs: {hit: "${{ steps.c.outputs.cache-hit }}"}
    steps:
      - id: c
        uses: actions/cache@v4
        with: ` + with + `
      - run: ` + after + `
`
}

const cacheWith = `{path: "~/.cache/x\n\n  build", key: k-2, restore-keys: "k-\n"}`

func TestNativeCache(t *testing.T) {
	for name, tc := range map[string]struct {
		have      []string
		hit, save string
	}{
		"miss":        {nil, "", "Cache saved with key: k-2"},
		"restore key": {[]string{"k-1"}, "false", "Cache saved with key: k-2"},
		"hit":         {[]string{"k-2"}, "true", "Cache hit occurred on the primary key k-2, not saving cache."},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCaches(tc.have...)
			res, rec := cacheRun(t, cacheStepJob(cacheWith, "step"), c, nil)
			if res.Conclusion != Success || res.Outputs["hit"] != tc.hit || !strings.Contains(rec.logs(1), tc.save) {
				t.Fatalf("%+v\n%s\n%s", res, rec.logs(1), annots(rec))
			}
			if c.restores[0] != "k-2|k-|/home/u/.cache/x,/w/build" {
				t.Fatal(c.restores)
			}
		})
	}
}

func TestNativeCacheNoSaveOnFailure(t *testing.T) {
	c := newCaches()
	res, rec := cacheRun(t, cacheStepJob(`{path: build, key: k}`, "step"), c, map[string]script{"step": exit(1)})
	if res.Conclusion != Failure || len(c.keys) != 0 || !strings.Contains(rec.ends(), "skipped") {
		t.Fatal(res, c.keys, rec.ends())
	}
}

func TestNativeCacheFailOnMiss(t *testing.T) {
	res, rec := cacheRun(t, cacheStepJob(`{path: build, key: k, fail-on-cache-miss: true}`, "step"), newCaches(), nil)
	if res.Conclusion != Failure || !strings.Contains(annots(rec), "fail-on-cache-miss is set. Input key: k") {
		t.Fatal(res, annots(rec))
	}
}

func TestNativeCacheWarnings(t *testing.T) {
	c := &fakeCaches{paths: map[string][]string{}, err: errBoom}
	res, rec := cacheRun(t, cacheStepJob(`{path: build, key: k, bogus: 1}`, "step"), c, nil)
	a := annots(rec)
	if res.Conclusion != Success || !strings.Contains(a, "Failed to restore") || !strings.Contains(a, "Failed to save") ||
		!strings.Contains(a, "Unexpected input(s) 'bogus'") {
		t.Fatal(res, a)
	}
}

func TestNativeCacheErrors(t *testing.T) {
	for name, with := range map[string]string{
		"no key":  `{path: build}`,
		"no path": `{key: k}`,
		"home":    `{path: "~", key: k}`,
	} {
		h := newHost()
		h.scripts = map[string]script{"step": exit(0)}
		res, rec := runWorkflow(t, context.Background(), cacheStepJob(with, "step"), h, Config{Transfers: newCaches()})
		if res.Conclusion != Failure || annots(rec) == "" {
			t.Fatal(name, res)
		}
	}
}

// TestCacheRealAction: no store, lookup-only or a pattern keep the real
// action (here: no action source, so the step fails trying to fetch it).
func TestCacheRealAction(t *testing.T) {
	for name, c := range map[string]struct {
		with   string
		caches *fakeCaches
	}{
		"no store":    {`{path: build, key: k}`, nil},
		"lookup-only": {`{path: build, key: k, lookup-only: true}`, newCaches()},
		"pattern":     {`{path: "**/x", key: k}`, newCaches()},
		"exclusion":   {`{path: "a\n! b", key: k}`, newCaches()},
	} {
		res, rec := cacheRun(t, cacheStepJob(c.with, "step"), c.caches, nil)
		if res.Conclusion != Failure || strings.Contains(rec.logs(1), "natively") {
			t.Fatal(name, res, rec.logs(1))
		}
	}
}

func TestInputHelpers(t *testing.T) {
	w := map[string]string{"P": " a \n\n!  b\n", "B": "True"}
	if got := strings.Join(inputList(w, "p"), ","); got != "a,!b" {
		t.Fatal(got)
	}
	if !inputBool(w, "b") || inputBool(w, "none") {
		t.Fatal("bool")
	}
}
