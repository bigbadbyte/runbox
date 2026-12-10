package configtest

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
)

// The golden files pin what the GitHub binary's config exposes: every key's
// flag (name, help, default, choices, profile and reload rules), its env
// name, and the -print-config of every example. The generic CI split (RFC
// 002) must not change them. Regenerate with UPDATE_GOLDEN=1 only for an
// intended change.

func checkGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", name+".golden")
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run with UPDATE_GOLDEN=1)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from %s (UPDATE_GOLDEN=1 to accept)", name, path)
	}
}

func TestGoldenFlags(t *testing.T) {
	fs := flag.NewFlagSet("x", flag.ContinueOnError)
	config.Flags(fs)
	var b bytes.Buffer
	fs.SetOutput(&b)
	fs.PrintDefaults()
	checkGolden(t, "flags", b.String())
}

func TestGoldenEnvNames(t *testing.T) {
	var b strings.Builder
	for _, o := range config.Keys() {
		b.WriteString(o.Key + " " + config.EnvName(o.Key) + "\n")
	}
	checkGolden(t, "env", b.String())
}

// -print-config of every example, temp paths replaced.
func TestGoldenPrintConfig(t *testing.T) {
	for _, ex := range examples(t) {
		t.Run(filepath.Base(ex), func(t *testing.T) {
			p := prepare(t, ex)
			c := config.Default()
			if err := config.LoadFile(c, p); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(ex, "06-") {
				mustSetDriver(t, c, "token", "github_pat_test")
			}
			caps := config.CapabilitiesFor("linux")
			if strings.Contains(ex, "-macos") {
				caps = config.CapabilitiesFor("darwin")
			}
			r, err := config.ResolveFor(caps, c, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			checkGolden(t, "print-config/"+strings.TrimSuffix(filepath.Base(ex), ".yaml"), scrubTemp(config.Dump(r)))
		})
	}
}

// scrubTemp replaces the test's temp directories (key and token files)
// with <tmp>.
func scrubTemp(s string) string {
	tmp := os.TempDir()
	out := []string{}
	for _, l := range strings.Split(s, "\n") {
		for {
			i := strings.Index(l, tmp+"/")
			if i < 0 {
				break
			}
			j := i + len(tmp) + 1
			for j < len(l) && l[j] != ' ' && l[j] != ',' && l[j] != '"' && l[j] != ']' {
				j++
			}
			l = l[:i] + "<tmp>/" + filepath.Base(l[i:j]) + l[j:]
		}
		out = append(out, l)
	}
	return strings.Join(out, "\n")
}
