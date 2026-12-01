package config

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"
)

func writeKey(t *testing.T) string {
	t.Helper()
	k := filepath.Join(t.TempDir(), "key.pem")
	if err := os.WriteFile(k, []byte("-----BEGIN RSA PRIVATE KEY-----\nx\n-----END RSA PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return k
}

func write(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	// only the placeholder value of privateKeyFile, never "KEY" inside PEM text
	if err := os.WriteFile(p, []byte(strings.ReplaceAll(body, "privateKeyFile: KEY", "privateKeyFile: "+writeKey(t))), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const base = `
url: https://github.com/bigbadbyte
app: {clientID: Iv1.abc, installationID: 42, privateKeyFile: KEY}
volumes: {shared: {hostPath: /srv/gha-shared}}
`

func TestDefaults(t *testing.T) {
	c, err := Load(write(t, base))
	if err != nil {
		t.Fatal(err)
	}
	if c.Name != "bbb-ci" || c.MaxRunners != 4 || c.Run.Runtime != "sysbox-runc" || c.Run.Network != "gha-ci" ||
		c.Volumes.Shared().MountPath != "/mnt/shared" || c.Volumes.Shared().Mode != "rwx" || c.Volumes.Repo().HostPath != "" || c.Run.Resources.Max.CPUs != 4 || c.Run.Resources.Max.MemoryMB != 10240 || c.Run.NamePrefix != "rbx-bbb-ci-" ||
		c.Run.Image != DefaultRunnerImage || c.Run.Timeouts.Lifetime.String() != "6h0m0s" {
		t.Fatalf("defaults: %+v", c)
	}
	if got := strings.Join(c.AllLabels(), ","); got != "bbb-ci,self-hosted,linux,x64" {
		t.Fatalf("default labels %q", got)
	}
}

func TestEmptyLabelsListClearsDefault(t *testing.T) {
	c, err := Load(write(t, base+"labels: []\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.AllLabels(), ","); got != "bbb-ci" {
		t.Fatalf("labels %q", got)
	}
}

func TestLabelsDedupeCaseInsensitive(t *testing.T) {
	c, err := Load(write(t, base+"labels: [self-hosted, Linux, x64, linux, bbb-CI]\n"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(c.AllLabels(), ","); got != "bbb-ci,self-hosted,Linux,x64" {
		t.Fatalf("labels %q", got)
	}
}

func TestPrecedenceFileEnvFlags(t *testing.T) {
	c := Default()
	if err := LoadFile(c, write(t, base+"maxRunners: 2\nminRunners: 1\nname: fromfile\n")); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GHA_SCALESET_MAXRUNNERS": "3", "GHA_SCALESET_NAME": "fromenv", "GHA_SCALESET_RUNNER_RESOURCES_MAX_CPUS": "1.5"}
	if err := ApplyEnv(c, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	apply := Flags(fs)
	if err := fs.Parse([]string{"--name", "fromflag", "--labels", "a,b", "--app.installationID", "7", "--runner.timeouts.lifetime", "90m"}); err != nil {
		t.Fatal(err)
	}
	if err := apply(c); err != nil {
		t.Fatal(err)
	}
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
	if c.Name != "fromflag" || c.MaxRunners != 3 || c.MinRunners != 1 || c.Run.Resources.Max.CPUs != 1.5 ||
		strings.Join(c.Labels, ",") != "a,b" || c.App.InstallationID != 7 || c.Run.Timeouts.Lifetime.String() != "1h30m0s" {
		t.Fatalf("precedence wrong: %+v", c)
	}
}

func TestFlagsOnlyNoFile(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	apply := Flags(fs)
	key := writeKey(t)
	if err := fs.Parse([]string{"--url", "https://github.com/x", "--app.clientID", "Iv1", "--app.installationID", "1", "--app.privateKeyFile", key}); err != nil {
		t.Fatal(err)
	}
	c := Default()
	if err := apply(c); err != nil {
		t.Fatal(err)
	}
	if err := c.Finalize(); err != nil {
		t.Fatal(err)
	}
}

func TestBadFlagValue(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	apply := Flags(fs)
	_ = fs.Parse([]string{"--maxRunners", "many"})
	if err := apply(Default()); err == nil || !strings.Contains(err.Error(), "--maxRunners") {
		t.Fatalf("want flag error, got %v", err)
	}
}

func TestEveryOptionHasFlagAndEnvAndSchemaEntry(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	Flags(fs)
	var schema map[string]any
	if err := json.Unmarshal(Schema(), &schema); err != nil {
		t.Fatal(err)
	}
	for _, o := range options {
		if fs.Lookup(o.key) == nil {
			t.Errorf("no flag for %s", o.key)
		}
		if o.cliOnlyKey { // CLI/env only: deliberately not in the file schema (rfc GHA-029)
			continue
		}
		node := schema
		for _, p := range strings.Split(o.key, ".") {
			props, _ := node["properties"].(map[string]any)
			n, ok := props[p].(map[string]any)
			if !ok {
				t.Errorf("schema missing %s", o.key)
				break
			}
			node = n
		}
	}
	if EnvName("app.clientID") != "RUNBOX_APP_CLIENTID" {
		t.Fatal(EnvName("app.clientID"))
	}
}

func TestEveryYAMLFieldIsAnOption(t *testing.T) {
	// Round-trip a Config through YAML; every leaf key must be in the option table.
	b, _ := yaml.Marshal(Default())
	var m map[string]any
	_ = yaml.Unmarshal(b, &m)
	keys := map[string]bool{}
	for _, o := range options {
		keys[o.key] = true
	}
	var walk func(prefix string, v map[string]any)
	walk = func(prefix string, v map[string]any) {
		for k, x := range v {
			full := strings.TrimPrefix(prefix+"."+k, ".")
			if sub, ok := x.(map[string]any); ok {
				walk(full, sub)
				continue
			}
			if !keys[full] {
				t.Errorf("config field %q has no option entry (no flag/schema)", full)
			}
		}
	}
	walk("", m)
}

func TestRejectsDangerousManagedVolumePaths(t *testing.T) {
	for _, p := range []string{"/", "/var/lib/docker", "/var/lib/sysbox", "/var/run/docker.sock", "/root", "/run/x", "/mnt", "/tmp", "/proc/1", "relative"} {
		for _, v := range []string{"shared", "repo", "workflow"} {
			body := strings.Replace(base, "volumes: {shared: {hostPath: /srv/gha-shared}}", "volumes: {"+v+": {hostPath: "+p+"}}", 1)
			if _, err := Load(write(t, body)); err == nil {
				t.Errorf("volumes.%s.hostPath %q should be rejected", v, p)
			}
		}
	}
	if _, err := Load(write(t, strings.Replace(base, "{hostPath: /srv/gha-shared}", "{hostPath: /var/run/docker.sock, unsafe: true}", 1))); err == nil ||
		!strings.Contains(err.Error(), "unsafe: not allowed on predefined") {
		t.Errorf("unsafe on predefined volume accepted: %v", err)
	}
	for _, m := range []string{"/", "/home/runner", "/var/lib/docker", "/etc", "relative"} {
		if _, err := Load(write(t, strings.Replace(base, "{hostPath: /srv/gha-shared}", "{hostPath: /srv/gha-shared, mountPath: "+m+"}", 1))); err == nil {
			t.Errorf("volumes.shared.mountPath %q should be rejected", m)
		}
	}
}

func TestVolumesMustNotOverlap(t *testing.T) {
	for _, repo := range []string{"/srv/gha-shared", "/srv/gha-shared/repos", "/srv"} {
		body := strings.Replace(base, "volumes: {shared: {hostPath: /srv/gha-shared}}", "volumes: {shared: {hostPath: /srv/gha-shared}, repo: {hostPath: "+repo+"}}", 1)
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("overlapping repo.hostPath %q accepted", repo)
		}
	}
	for _, vols := range []string{
		"{shared: {hostPath: /srv/gha-shared, mountPath: /mnt/x}, repo: {hostPath: /srv/gha-repo, mountPath: /mnt/x}}",
		"{shared: {hostPath: /srv/gha-shared}, workflow: {hostPath: /srv/gha-shared/wf}}",
		"{shared: {hostPath: /srv/gha-shared}, repo: {hostPath: /srv/gha-repo}, workflow: {hostPath: /srv/gha-repo}}",
		"{shared: {hostPath: /srv/gha-shared}, workflow: {hostPath: /srv/gha-wf, mountPath: /mnt/shared/wf}}",
	} {
		body := strings.Replace(base, "volumes: {shared: {hostPath: /srv/gha-shared}}", "volumes: "+vols, 1)
		if _, err := Load(write(t, body)); err == nil {
			t.Errorf("overlapping volumes accepted: %s", vols)
		}
	}
	ok := strings.Replace(base, "volumes: {shared: {hostPath: /srv/gha-shared}}",
		"volumes: {shared: {hostPath: /srv/gha-shared}, repo: {hostPath: /srv/gha-repo}, workflow: {hostPath: /srv/gha-wf}}", 1)
	if _, err := Load(write(t, ok)); err != nil {
		t.Fatal(err)
	}
}

func TestUnknownFieldsRejected(t *testing.T) {
	if _, err := Load(write(t, base+"bogus: 1\n")); err == nil {
		t.Fatal("unknown key should fail")
	}
}

func TestNeedsCredentials(t *testing.T) {
	if _, err := Load(write(t, "url: https://github.com/x\n")); err == nil {
		t.Fatal("missing credentials should fail")
	}
}

// --- schema ---------------------------------------------------------------

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(Schema()))
	if err != nil {
		t.Fatal(err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource(SchemaID, doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile(SchemaID)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func yamlToJSONValue(t *testing.T, path string) any {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := yaml.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	j, _ := json.Marshal(v)
	out, err := jsonschema.UnmarshalJSON(bytes.NewReader(j))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestCommittedSchemaUpToDate(t *testing.T) {
	committed, err := os.ReadFile("../../config.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(committed, Schema()) {
		t.Fatal("config.schema.json is stale: run `make schema`")
	}
}

func TestSchemaRejectsBadDocs(t *testing.T) {
	s := compileSchema(t)
	bad := []string{
		"bogus: 1\n",
		"maxRunners: 0\n",
		"logLevel: verbose\n",
		"runner: {maxLifetime: forever}\n",
		"runner: {nope: 1}\n",
		"labels: [a, a]\n",
		"url: ftp://x\n",
		"aux: {default: {url: https://github.com/x}}\n",
		"aux: {root: {url: https://github.com/x}}\n", // rfc GHA-017: the root's metrics name
	}
	for _, d := range bad {
		p := filepath.Join(t.TempDir(), "b.yaml")
		_ = os.WriteFile(p, []byte(d), 0o600)
		if err := s.Validate(yamlToJSONValue(t, p)); err == nil {
			t.Errorf("schema accepted %q", d)
		}
	}
}

// --- examples ---------------------------------------------------------------

func examples(t *testing.T) []string {
	t.Helper()
	m, _ := filepath.Glob("../../examples/*.yaml")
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
			c := Default()
			if err := LoadFile(c, prepare(t, ex)); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(ex, "06-") { // token comes from env
				c.Token = "github_pat_test"
			}
			caps := HostCapabilities()
			if strings.Contains(ex, "-macos") { // must be valid for the darwin binary
				caps = CapabilitiesFor("darwin")
			}
			r, err := ResolveFor(caps, c, nil, nil)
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
	keys := yamlKeys(t, "../../examples/99-advanced.yaml")
	b, _ := os.ReadFile("../../examples/99-advanced.yaml")
	// volumes: every predefined volume and at least one extra, each with every field
	for _, prefix := range []string{"", "aux.gloss."} {
		for _, n := range PredefinedVolumes {
			for _, f := range []string{"hostPath", "mountPath", "mode"} {
				if !keys[prefix+"volumes."+n+"."+f] {
					t.Errorf("99-advanced.yaml does not set %svolumes.%s.%s", prefix, n, f)
				}
			}
		}
	}
	extraFields := map[string]bool{}
	for k := range keys {
		if n, f, ok := parseVolumeKey(k); ok && !isPredefined(n) {
			extraFields[f] = true
		}
	}
	for _, f := range volumeFields {
		if !extraFields[f] {
			t.Errorf("99-advanced.yaml: no extra volume sets %s", f)
		}
	}
	for _, o := range options {
		if o.cliOnlyKey { // can't be in a file: shown in 07-flags-and-env-only.sh
			continue
		}
		// Alternatives shown commented out at the root on purpose (one of each pair).
		if o.key == "token" || o.key == "app.privateKey" || o.key == "runner.imageAuth.password" || o.key == "runner.registryMirror" {
			leaf := o.key[strings.LastIndex(o.key, ".")+1:]
			if !strings.Contains(string(b), "# "+leaf+":") {
				t.Errorf("99-advanced.yaml does not show %s (commented)", o.key)
			}
			continue
		}
		if !keys[o.key] {
			t.Errorf("99-advanced.yaml does not set %s", o.key)
		}
	}
}

func indent(key string) string { return strings.Repeat("  ", strings.Count(key, ".")) }

func TestAdvancedExampleShowsEveryProfileKey(t *testing.T) {
	keys := yamlKeys(t, "../../examples/99-advanced.yaml")
	profile := "gloss" // the fully-specified profile; acme shows minimal overrides
	if profile == "" {
		t.Fatal("99-advanced.yaml has no aux profile")
	}
	for _, o := range options {
		if o.rootOnly || o.key == "token" || strings.HasPrefix(o.key, "volumes.") {
			continue
		}
		if !keys["aux."+profile+"."+o.key] {
			t.Errorf("aux.%s in 99-advanced.yaml does not set %s", profile, o.key)
		}
	}
}

func TestFlagsExampleUsesRealFlags(t *testing.T) {
	scripts, _ := filepath.Glob("../../examples/*.sh")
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
	Flags(fs)
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "--") {
			name := strings.Fields(line)[0][2:]
			if _, _, err := RootVolumeArgs([]string{"--" + name, "x"}); strings.HasPrefix(name, "volumes.") {
				if err != nil {
					t.Errorf("example uses invalid volume flag --%s: %v", name, err)
				}
				continue
			}
			if fs.Lookup(name) == nil {
				t.Errorf("example uses unknown flag --%s", name)
			}
		}
		if strings.HasPrefix(line, "export RUNBOX_VOLUMES_") {
			if _, err := RootVolumeEnv([]string{strings.TrimPrefix(line, "export ")}); err != nil {
				t.Errorf("example uses invalid volume env: %v", err)
			}
			continue
		}
		if strings.HasPrefix(line, "export GHA_SCALESET_") {
			t.Errorf("example uses the old env prefix: %s", line)
		}
		if strings.HasPrefix(line, "export RUNBOX_") {
			env := strings.SplitN(strings.TrimPrefix(line, "export "), "=", 2)[0]
			found := false
			for _, o := range options {
				if EnvName(o.key) == env {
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
	keys := yamlKeys(t, "../../examples/99-advanced.yaml")
	n := 0
	for k := range keys {
		if strings.HasPrefix(k, "aux.acme.") {
			n++
		}
	}
	if n == 0 || n > 5 {
		t.Fatalf("aux.acme should show a minimal override set (1-5 keys), has %d", n)
	}
	r, err := func() (*Resolved, error) {
		c := Default()
		if err := LoadFile(c, prepare(t, "../../examples/99-advanced.yaml")); err != nil {
			return nil, err
		}
		return Resolve(c, nil, nil)
	}()
	if err != nil {
		t.Fatal(err)
	}
	a := profile(t, r, "acme")
	if a.App != (AppConfig{}) || !strings.HasPrefix(a.Token, "github_pat_") {
		t.Fatalf("acme should use a token with the root App cleared (app: ~): app=%+v token=%q", a.App, a.Token)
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
	const ex = "../../examples/19-cloned-docker-volume.yaml"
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
