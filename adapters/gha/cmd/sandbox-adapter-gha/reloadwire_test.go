package main

import (
	"context"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/configuration"
	"github.com/bigbadbyte/runbox/engine"
)

func TestRunningGateway(t *testing.T) {
	r := &config.Resolved{}
	if _, ok := runningGateway(r); ok {
		t.Fatal("unresolved")
	}
	r.DNS.Listen = "10.0.0.1:53"
	if gw, ok := runningGateway(r); !ok || gw != netip.MustParseAddr("10.0.0.1") {
		t.Fatal(gw, ok)
	}
	r.RegistryCache.Listen = "nohost:x"
	if _, ok := runningGateway(r); !ok {
		t.Fatal("falls through to dns")
	}
}

func TestWithGateway(t *testing.T) {
	running := resolved(t, "")
	running.DNS.Listen = "10.0.0.1:53"
	res, err := withGateway(docResolver(nil, fakeEnv()), running)([]byte(reloadBase))
	if err != nil {
		t.Fatal(err)
	}
	if config.ListenHost(res.DNS.Listen) != "10.0.0.1" {
		t.Fatalf("dns listen %q", res.DNS.Listen)
	}
	if _, err := withGateway(docResolver(nil, fakeEnv()), running)([]byte("maxRunners: x\n")); err == nil {
		t.Fatal("bad doc accepted")
	}
}

func TestTreeProfiles(t *testing.T) {
	s := configuration.NewStatic(map[string]any{"profiles": map[string]any{"a": map[string]any{"x": "1"}, "b": map[string]any{"y": "2"}}, "user": "u"})
	got := treeProfiles(s)
	if len(got) != 2 || !got["a"] || !got["b"] {
		t.Fatal(got)
	}
}

// The dropped child reloads the copy its parent keeps; anything else owns
// the source.
func TestDocSourceFor(t *testing.T) {
	d := d0()
	d.env = fakeEnv(envDocFile + "=/state/doc.yaml")
	if s, err := docSourceFor(config.ConfigSource{}, "/c.yaml", d, discard()); err != nil || s.Name() != fileSource("/c.yaml").Name() {
		t.Fatal("not a child: the -config file", s.Name(), err)
	}
	d.isChild = func() bool { return true }
	s, err := docSourceFor(config.ConfigSource{}, "/c.yaml", d, discard())
	if err != nil || s.Name() != (configuration.FileSource{Path: "/state/doc.yaml"}).Name() {
		t.Fatal(s.Name(), err)
	}
}

func TestRootShape(t *testing.T) {
	a := resolved(t, auxYAML)
	b := resolved(t, auxYAML+"limits: {cpus: 8}\n")
	if got := rootShapeChanged(a, a); len(got) != 0 {
		t.Fatal(got)
	}
	if got := rootShapeChanged(a, b); !slices.Contains(got, "limits") || !slices.Contains(got, "slices") {
		t.Fatal(got)
	}
	// only on one side: not the root phase's
	if got := rootShapeChanged(resolved(t, ""), a); len(got) != 0 {
		t.Fatal(got)
	}
	repo := t.TempDir()
	if !needsVolumeCaps(resolved(t, "volumes: {repo: {hostPath: "+repo+"}}\n")) || needsVolumeCaps(a) {
		t.Fatal("volume caps")
	}
	// a managed clone image's size is live, the image itself is not
	clone := func(size string) *config.Resolved {
		return resolved(t, "volumes: {data: {mountPath: /data, source: {clone: {uri: /srv/c, image: {size: "+size+"}}}}}\n")
	}
	if got := rootShapeChanged(clone("2G"), clone("3G")); len(got) != 0 {
		t.Fatal(got)
	}
	if got := rootShapeChanged(resolved(t, ""), clone("2G")); len(got) == 0 {
		t.Fatal("added image")
	}
	if value(func() {}) == "" {
		t.Fatal("value of an unmarshalable")
	}
}

// restartKeys: restart-class keys of profiles on both sides, and root.
func TestRestartKeys(t *testing.T) {
	a := resolved(t, auxYAML)
	b := resolved(t, auxYAML+"logFormat: json\n")
	if got := restartKeys(a, b); !slices.Contains(got, "logFormat") {
		t.Fatal(got)
	}
	if got := restartKeys(resolved(t, ""), a); len(got) != 0 {
		t.Fatalf("added profile: %v", got)
	}
}

// pullImage uses the credentials only when set and the engine can.
func TestPullImage(t *testing.T) {
	e := newEngine()
	ctx := context.Background()
	if err := pullImage(ctx, e, "a:1", config.ImageAuth{}); err != nil {
		t.Fatal(err)
	}
	if err := pullImage(ctx, e, "a:2", config.ImageAuth{Username: "u", Password: "p"}); err != nil || e.Auth.Username != "u" {
		t.Fatal(err, e.Auth)
	}
	if err := pullImage(ctx, noAuth{e}, "a:3", config.ImageAuth{Username: "u"}); err == nil {
		t.Fatal("no AuthPuller accepted")
	}
}

// noAuth hides the engine's AuthPuller.
type noAuth struct{ engine.Engine }

func TestOnStart(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	writeFile(t, cfg, reloadBase)
	first, _ := docResolver(nil, fakeEnv())([]byte(reloadBase))
	w, err := newParentWatch(watchSpec{cfgPath: cfg, docFile: filepath.Join(dir, "doc.yaml"), resolve: docResolver(nil, fakeEnv())}, first, discard())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	start := w.onStart(ctx, config.ConfigSource{})
	done := make(chan struct{})
	go func() { start(func(os.Signal) error { return nil }); close(done) }()
	cancel()
	<-done
	if w.signal == nil {
		t.Fatal("signal not set")
	}
}
