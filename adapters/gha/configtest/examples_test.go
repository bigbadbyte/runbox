package configtest

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"gopkg.in/yaml.v3"
)

func TestCommittedSchemaUpToDate(t *testing.T) {
	committed, err := os.ReadFile("../config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		committed = config.Schema()
		if err := os.WriteFile("../config.schema.json", committed, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(committed, config.Schema()) {
		t.Fatal("config.schema.json is stale: UPDATE_GOLDEN=1 go test ./configtest")
	}
}

func examples(t *testing.T) []string {
	t.Helper()
	m, _ := filepath.Glob("../examples/*.yaml")
	if len(m) < 5 {
		t.Fatalf("expected examples, found %v", m)
	}
	sort.Strings(m)
	return m
}

// prepare rewrites absolute key paths so examples load on any machine.
func prepare(t *testing.T, path string) string {
	t.Helper()
	b, _ := os.ReadFile(path)
	s := string(b)
	for _, k := range []string{"/etc/gha-scaleset/app.pem", "/etc/gha-scaleset/gloss.pem", "/Users/ci/.config/gha-scaleset/app.pem"} {
		s = strings.ReplaceAll(s, k, writeKey(t))
	}
	// registry token files (rfc GHA-028)
	tok := filepath.Join(t.TempDir(), "registry.token")
	_ = os.WriteFile(tok, []byte("tok\n"), 0o600)
	for _, k := range []string{"/etc/gha-scaleset/ghcr-read.token"} {
		s = strings.ReplaceAll(s, k, tok)
	}
	p := filepath.Join(t.TempDir(), filepath.Base(path))
	_ = os.WriteFile(p, []byte(s), 0o600)
	return p
}

func TestExamplesValidateAgainstSchemaAndLoader(t *testing.T) {
	s := compileSchema(t)
	for _, ex := range examples(t) {
		t.Run(filepath.Base(ex), func(t *testing.T) {
			if err := s.Validate(yamlToJSONValue(t, ex)); err != nil {
				t.Fatalf("schema: %v", err)
			}
			c := config.Default()
			if err := config.LoadFile(c, prepare(t, ex)); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(ex, "06-") { // token comes from env
				mustSetDriver(t, c, "token", "github_pat_test")
			}
			caps := config.HostCapabilities()
			if strings.Contains(ex, "-macos") { // must be valid for the darwin binary
				caps = config.CapabilitiesFor("darwin")
			}
			r, err := config.ResolveFor(caps, c, nil, nil)
			if err != nil {
				t.Fatalf("loader: %v", err)
			}
			if len(r.Profiles) == 0 {
				t.Fatal("no active profile")
			}
		})
	}
}

// yamlKeys returns every dotted leaf key present in a YAML document.
func yamlKeys(t *testing.T, path string) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := yaml.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	var walk func(prefix string, v map[string]any)
	walk = func(prefix string, v map[string]any) {
		for k, x := range v {
			full := strings.TrimPrefix(prefix+"."+k, ".")
			if sub, ok := x.(map[string]any); ok {
				walk(full, sub)
				continue
			}
			out[full] = true
		}
	}
	walk("", m)
	return out
}

func TestAdvancedExampleCoversEveryOption(t *testing.T) {
	keys := yamlKeys(t, "../examples/99-advanced.yaml")
	b, _ := os.ReadFile("../examples/99-advanced.yaml")
	// volumes: every predefined volume and at least one extra, each with every field
	for _, prefix := range []string{"", "aux.gloss."} {
		for _, n := range config.PredefinedVolumes {
			for _, f := range []string{"hostPath", "mountPath", "mode"} {
				if !keys[prefix+"volumes."+n+"."+f] {
					t.Errorf("99-advanced.yaml does not set %svolumes.%s.%s", prefix, n, f)
				}
			}
		}
	}
	extraFields := map[string]bool{}
	for k := range keys {
		if f, ok := extraVolumeField(k); ok {
			extraFields[f] = true
		}
	}
	for _, f := range config.VolumeFields() {
		if !extraFields[f] {
			t.Errorf("99-advanced.yaml: no extra volume sets %s", f)
		}
	}
	for _, o := range config.Keys() {
		if o.CLIOnly { // can't be in a file: shown in 07-flags-and-env-only.sh
			continue
		}
		// Alternatives shown commented out at the root on purpose (one of each pair).
		if o.Key == "token" || o.Key == "app.privateKey" || o.Key == "runner.imageAuth.password" || o.Key == "runner.registryMirror" {
			leaf := o.Key[strings.LastIndex(o.Key, ".")+1:]
			if !strings.Contains(string(b), "# "+leaf+":") {
				t.Errorf("99-advanced.yaml does not show %s (commented)", o.Key)
			}
			continue
		}
		if !keys[o.Key] {
			t.Errorf("99-advanced.yaml does not set %s", o.Key)
		}
	}
}

// extraVolumeField: the field of volumes.<name>.<field> for an extra
// (not predefined) volume.
func extraVolumeField(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, "volumes.")
	if !ok {
		return "", false
	}
	n, f, ok := strings.Cut(rest, ".")
	return f, ok && !slices.Contains(config.PredefinedVolumes, n)
}

func TestAdvancedExampleShowsEveryProfileKey(t *testing.T) {
	keys := yamlKeys(t, "../examples/99-advanced.yaml")
	profile := "gloss" // the fully-specified profile; acme shows minimal overrides
	if profile == "" {
		t.Fatal("99-advanced.yaml has no aux profile")
	}
	for _, o := range config.Keys() {
		if o.RootOnly || o.Key == "token" || strings.HasPrefix(o.Key, "volumes.") {
			continue
		}
		if !keys["aux."+profile+"."+o.Key] {
			t.Errorf("aux.%s in 99-advanced.yaml does not set %s", profile, o.Key)
		}
	}
}

func TestFlagsExampleUsesRealFlags(t *testing.T) {
	scripts, _ := filepath.Glob("../examples/*.sh")
	if len(scripts) < 2 {
		t.Fatalf("expected the flag examples, found %v", scripts)
	}
	for _, s := range scripts {
		t.Run(filepath.Base(s), func(t *testing.T) { checkFlagsExample(t, s) })
	}
}

// checkFlagsExample: every --flag and exported GHA_SCALESET_ env in a
// shell example is a real option.
func checkFlagsExample(t *testing.T, path string) {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	config.Flags(fs)
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "--") {
			name := strings.Fields(line)[0][2:]
			if _, _, err := config.RootVolumeArgs([]string{"--" + name, "x"}); strings.HasPrefix(name, "volumes.") {
				if err != nil {
					t.Errorf("example uses invalid volume flag --%s: %v", name, err)
				}
				continue
			}
			if fs.Lookup(name) == nil {
				t.Errorf("example uses unknown flag --%s", name)
			}
		}
		if strings.HasPrefix(line, "export GHA_SCALESET_VOLUMES_") {
			if _, err := config.RootVolumeEnv([]string{strings.TrimPrefix(line, "export ")}); err != nil {
				t.Errorf("example uses invalid volume env: %v", err)
			}
			continue
		}
		if strings.HasPrefix(line, "export GHA_SCALESET_") {
			env := strings.SplitN(strings.TrimPrefix(line, "export "), "=", 2)[0]
			found := false
			for _, o := range config.Keys() {
				if config.EnvName(o.Key) == env {
					found = true
				}
			}
			if !found {
				t.Errorf("example uses unknown env %s", env)
			}
		}
	}
}

func TestAdvancedExampleHasMinimalProfile(t *testing.T) {
	keys := yamlKeys(t, "../examples/99-advanced.yaml")
	n := 0
	for k := range keys {
		if strings.HasPrefix(k, "aux.acme.") {
			n++
		}
	}
	if n == 0 || n > 5 {
		t.Fatalf("aux.acme should show a minimal override set (1-5 keys), has %d", n)
	}
	r, err := func() (*config.Resolved, error) {
		c := config.Default()
		if err := config.LoadFile(c, prepare(t, "../examples/99-advanced.yaml")); err != nil {
			return nil, err
		}
		return config.Resolve(c, nil, nil)
	}()
	if err != nil {
		t.Fatal(err)
	}
	a := profile(t, r, "acme")
	if hasApp(a) || !strings.HasPrefix(a.DriverValue("token"), "github_pat_") {
		t.Fatalf("acme should use a token with the root App cleared (app: ~): app=%+v token=%q", a.DriverValues, a.DriverValue("token"))
	}
	if a.Run.Resources.Max.CPUs != 6 || a.Volumes.Repo().HostPath != "/srv/gha/repos" {
		t.Fatalf("acme should inherit root values: %+v", a.Run)
	}
}

// cloneVolumeKeys: every key of a cloned volume. 99-advanced can't show
// them (exclusive with the root's runner disk cap), so example 19 must.
var cloneVolumeKeys = []string{"mountPath", "mode", "flags", "maxSize", "source.clone.backend", "source.clone.uri", "source.clone.maxSize",
	"source.clone.image.size", "source.clone.image.file", "source.clone.image.preallocate",
	"source.clone.space.slack", "source.clone.space.reserve", "source.clone.space.warn",
	"source.clone.refresh.interval", "source.clone.refresh.when.repo", "source.clone.refresh.when.workflows",
	"source.clone.refresh.when.events", "source.clone.refresh.when.refs", "source.clone.refresh.when.protectedRef", "source.clone.refresh.when.fork",
	"source.clone.refresh.when.result", "source.clone.refresh.prepare.type", "source.clone.refresh.prepare.delete"}

func TestCloneExampleCoversEveryField(t *testing.T) {
	const ex = "../examples/19-cloned-docker-volume.yaml"
	keys := yamlKeys(t, ex)
	b, _ := os.ReadFile(ex)
	for _, f := range cloneVolumeKeys {
		if keys["volumes.dockerdata."+f] {
			continue
		}
		// fields of list items (refresh.when, refresh.prepare): by name
		leaf := f[strings.LastIndex(f, ".")+1:]
		if !strings.Contains(string(b), leaf+":") {
			t.Errorf("%s does not set volumes.dockerdata.%s", filepath.Base(ex), f)
		}
	}
}
func TestNoStaleNamesInSchemaAndExamples(t *testing.T) {
	stale := []string{"gha-scaleset gateway", "gha-gateway", "GHA_GATEWAY_", "/srv/gha/cache", "gateway.enabled",
		"gateway-storage.sh", "created + firewalled by deploy/setup-network.sh", "no gateway for"}
	check := func(name, s string) {
		for _, x := range stale {
			if strings.Contains(s, x) {
				t.Errorf("%s mentions %q", name, x)
			}
		}
	}
	check("schema", string(config.Schema()))
	ents, _ := os.ReadDir("../examples")
	for _, e := range ents {
		b, _ := os.ReadFile("../examples/" + e.Name())
		check("examples/"+e.Name(), string(b))

	}
}

func TestReadmeRuntimesTableUpToDate(t *testing.T) {
	b, err := os.ReadFile("../PARITY.md")
	if err != nil {
		t.Fatal(err)
	}
	const begin, end = "<!-- runtimes:begin -->\n", "<!-- runtimes:end -->"
	s := string(b)
	i, j := strings.Index(s, begin), strings.Index(s, end)
	if i < 0 || j < i {
		t.Fatal("PARITY.md lacks the runtimes markers")
	}
	want := config.RuntimesMarkdown()
	if got := s[i+len(begin) : j]; got != want {
		if os.Getenv("UPDATE_README") != "" {
			if err := os.WriteFile("../PARITY.md", []byte(s[:i+len(begin)]+want+s[j:]), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatalf("PARITY.md runtimes table is stale (UPDATE_README=1 go test ./configtest -run Readme):\n%s", want)
	}
}

// The soak's GitHub side (deploy/soak/gh-config.yaml, RFC 011) loads: the
// token comes from env, its own network, no shared host services.
func TestSoakGitHubConfig(t *testing.T) {
	const f = "../../../deploy/soak/gh-config.yaml"
	if err := compileSchema(t).Validate(yamlToJSONValue(t, f)); err != nil {
		t.Fatalf("schema: %v", err)
	}
	c := config.Default()
	if err := config.LoadFile(c, f); err != nil {
		t.Fatal(err)
	}
	mustSetDriver(t, c, "token", "github_pat_test")
	r, err := config.Resolve(c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	p := r.Profiles[0].Config
	if p.Run.Network != "rbxgh-ci" || p.DNS.Enabled || p.RegistryCache.Enabled {
		t.Fatalf("network %q dns %v cache %v", p.Run.Network, p.DNS.Enabled, p.RegistryCache.Enabled)
	}
}
