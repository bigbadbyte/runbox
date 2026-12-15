package spec

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

// RFC 003 acceptance: real GitHub workflows parse with no errors, and each
// unsupported key or event gives a warning. The warnings are pinned.
func TestCorpus(t *testing.T) {
	files, err := filepath.Glob("testdata/gha/*/*.y*ml")
	if err != nil || len(files) < 50 {
		t.Fatalf("corpus: %d files, %v", len(files), err)
	}
	var all []string
	for _, f := range files {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		w, ds := Parse(strings.TrimPrefix(f, "testdata/gha/"), src)
		if ds.HasErrors() {
			t.Errorf("%s:\n%s", f, ds.Errors())
		}
		if len(w.Jobs) == 0 || len(w.On) == 0 {
			t.Errorf("%s: no jobs or triggers", f)
		}
		if s := ds.String(); s != "" {
			all = append(all, s)
		}
	}
	golden(t, "testdata/gha/warnings.golden", strings.Join(all, "\n")+"\n")
}

func golden(t *testing.T, path, got string) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		t.Errorf("%s differs (go test ./spec -run %s -update):\n%s", path, t.Name(), got)
	}
}

// The runbox examples (examples/workflows) and the soak suite parse with no
// errors and no warnings: every key they use is supported.
func TestExamplesParseClean(t *testing.T) {
	ex, _ := filepath.Glob("../examples/workflows/*.yml")
	soak, _ := filepath.Glob("../testdata/soak/*.yml")
	if len(ex) < 4 || len(soak) == 0 {
		t.Fatal(ex, soak)
	}
	for _, f := range append(ex, soak...) {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if _, ds := Parse(filepath.Base(f), src); ds.String() != "" {
			t.Errorf("%s:\n%s", f, ds)
		}
	}
}
