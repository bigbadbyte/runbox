package engine_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/engine"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

var bg = context.Background()

func newBackend(t *testing.T, e *sandboxtest.Engine, mutate func(*engine.Config)) *engine.Backend {
	t.Helper()
	cfg := engine.Config{
		Name: "sysbox", Runtime: "sysbox-runc",
		Properties: sandbox.NewSet(sandbox.PropUserNS, sandbox.PropHostNetwork),
		Options:    engine.Options{Engine: e, Image: "img:1", StateDir: filepath.Join(t.TempDir(), "state")},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	b, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestContract(t *testing.T) {
	var dir string
	var e *sandboxtest.Engine
	sandboxtest.Contract(t, sandboxtest.Harness{
		New: func(t *testing.T) sandbox.Backend {
			dir, e = t.TempDir(), &sandboxtest.Engine{}
			return newBackend(t, e, func(c *engine.Config) { c.StateDir = dir })
		},
		Restart: func(t *testing.T, _ sandbox.Backend) sandbox.Backend {
			return newBackend(t, e, func(c *engine.Config) { c.StateDir = dir })
		},
	})
}

func TestNewValidates(t *testing.T) {
	_, err := engine.New(engine.Config{Options: engine.Options{StateDir: "rel"}})
	if !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	for _, want := range []string{"name", "runtime", "image", "engine", "state dir"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not name %s", err, want)
		}
	}
	b, err := engine.New(engine.Config{Name: "x", Runtime: "r", Options: engine.Options{Image: "i", Engine: &sandboxtest.Engine{}}})
	if err != nil || b.Name() != "x" {
		t.Fatalf("defaults: %v", err)
	}
}

func TestFeaturesFollowProperties(t *testing.T) {
	withHost := newBackend(t, &sandboxtest.Engine{}, nil)
	if !withHost.Features().Has(sandbox.FeatureNetworkHost) || !withHost.Properties().Has(sandbox.PropUserNS) {
		t.Fatal("host_network property must enable network.host")
	}
	noHost := newBackend(t, &sandboxtest.Engine{}, func(c *engine.Config) { c.Properties = sandbox.NewSet(sandbox.PropUserNS) })
	if noHost.Features().Has(sandbox.FeatureNetworkHost) {
		t.Fatal("network.host without host_network")
	}
	for _, f := range []sandbox.Feature{sandbox.FeatureIDMap, sandbox.FeatureRootFSDir, sandbox.FeatureExecFiles} {
		if noHost.Features().Has(f) {
			t.Errorf("%s must not be offered: the runtime owns it or it is not built", f)
		}
	}
}

func TestPreflight(t *testing.T) {
	e := &sandboxtest.Engine{RuntimeList: []string{"runc", "sysbox-runc"}}
	if err := newBackend(t, e, nil).Preflight(bg); err != nil {
		t.Fatalf("ready host: %v", err)
	}
	cases := map[string]struct {
		e    *sandboxtest.Engine
		chk  func(context.Context) error
		want string
	}{
		"check":       {e, func(context.Context) error { return errors.New("no /dev/kvm") }, "no /dev/kvm"},
		"engine down": {&sandboxtest.Engine{Errs: map[string]error{"runtimes": errors.New("dial")}}, nil, "engine: dial"},
		"runtime": {&sandboxtest.Engine{RuntimeList: []string{"runc", "io.containerd.runc.v2"}}, nil,
			`runtime "sysbox-runc" not registered in the engine (have: io.containerd.runc.v2, runc)`},
		"image": {&sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}, Errs: map[string]error{"image": errors.New("pull denied")}},
			nil, "image img:1: pull denied"},
	}
	for name, c := range cases {
		b := newBackend(t, c.e, func(cfg *engine.Config) {
			if c.chk != nil {
				cfg.Checks = []func(context.Context) error{c.chk}
			}
		})
		if err := b.Preflight(bg); err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "sysbox: ") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The container the engine is asked for: runtime, owner labels, limits,
// mounts, network; and nothing that could grant privilege exists in the port.
func TestCreateContainer(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	s := sandbox.Spec{
		Owner: "wisp/a b", Name: "tenant.acme", Env: []string{"A=1"}, Network: sandbox.NetworkHost,
		Limits: sandbox.Limits{CPUMillis: 1500, MemoryBytes: 1 << 30, Pids: 128}, RootFS: sandbox.RootFS{ReadOnly: true},
		Mounts: []sandbox.Mount{{Source: "/srv/data", Target: "/data"}}, Labels: map[string]string{"team": "x"},
	}
	sb, err := b.Create(bg, s)
	if err != nil {
		t.Fatal(err)
	}
	if sb.ID() != "sandbox-wisp_a_b.tenant.acme" {
		t.Fatalf("id %q", sb.ID())
	}
	checkContainer(t, e.Runs()[0], s)
	if e.Runs()[0].PrivilegeGain {
		t.Fatal("privilege gain by default")
	}
	s.Init, s.Name = []string{"/agent"}, "agent"
	if _, err := b.Create(bg, s); err != nil || !slices.Equal(e.Runs()[1].Init, []string{"/agent"}) {
		t.Fatalf("init: %v", err)
	}
}

func TestCreatePrivilegeGain(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, func(c *engine.Config) { c.PrivilegeGain = true })
	if _, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"}); err != nil || !e.Runs()[0].PrivilegeGain {
		t.Fatalf("privilege gain lost: %v", err)
	}
}

// Spec.Image, a named network and DNS reach the container; an image other
// than the default is ensured before the run.
func TestCreateImageNetworkDNS(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	s := sandbox.Spec{Owner: "gha", Name: "r1", Image: "runner:2", Network: "gha-ci", DNS: []string{"10.213.0.1"}}
	if _, err := b.Create(bg, s); err != nil {
		t.Fatal(err)
	}
	c := e.Runs()[0]
	if c.Image != "runner:2" || c.Network != "gha-ci" || !slices.Equal(c.DNS, s.DNS) {
		t.Fatalf("container: %+v", c)
	}
	bad := &sandboxtest.Engine{Errs: map[string]error{"image": errors.New("pull denied")}}
	if _, err := newBackend(t, bad, nil).Create(bg, s); err == nil || !strings.Contains(err.Error(), "image runner:2: pull denied") {
		t.Fatalf("missing image: %v", err)
	}
	if len(bad.Runs()) != 0 {
		t.Fatal("ran without the image")
	}
	s.Image, s.Name = "", "r2"
	if _, err := newBackend(t, bad, nil).Create(bg, s); err != nil || bad.Runs()[0].Image != "img:1" {
		t.Fatalf("default image is Preflight's, not re-ensured: %v", err)
	}
}

// A service spec runs the image's own init in its owner's job sandbox
// network, with no hostname; host entries reach the container as given.
func TestCreateServiceShare(t *testing.T) {
	e := &sandboxtest.Engine{}
	b := newBackend(t, e, nil)
	job := sandbox.Spec{Owner: "o", Name: "job", Hosts: []sandbox.HostEntry{{Name: "db", Addr: "127.0.0.1"}}}
	svc := sandbox.Spec{Owner: "o", Name: "svc", Image: "redis:7", ImageInit: true, ShareNetwork: "job"}
	if _, err := b.Create(bg, svc); err == nil {
		t.Fatal("joined a missing sandbox")
	}
	for _, s := range []sandbox.Spec{job, svc} {
		if _, err := b.Create(bg, s); err != nil {
			t.Fatal(err)
		}
	}
	checkService(t, e.Runs()[0], e.Runs()[1], job.Hosts)
	feats := b.Features()
	for _, f := range []sandbox.Feature{sandbox.FeatureImageInit, sandbox.FeatureNetworkShare, sandbox.FeatureHosts} {
		if !feats.Has(f) {
			t.Errorf("missing %s", f)
		}
	}
}

func checkService(t *testing.T, j, c engine.Container, hosts []sandbox.HostEntry) {
	t.Helper()
	if !slices.Equal(j.Hosts, hosts) || j.Share != "" || !slices.Equal(j.Init, engine.KeepaliveArgs) {
		t.Fatalf("job: %+v", j)
	}
	if c.Init != nil || c.Share != j.Name || c.Network != "" || c.Hostname != "" || !c.TinyInit {
		t.Fatalf("service: %+v", c)
	}
}

func checkContainer(t *testing.T, c engine.Container, s sandbox.Spec) {
	t.Helper()
	if c.Runtime != "sysbox-runc" || c.Image != "img:1" || c.Hostname != engine.DefaultHostname || !c.TinyInit || !c.ReadOnly {
		t.Fatalf("container: %+v", c)
	}
	if !slices.Equal(c.Init, engine.KeepaliveArgs) || !slices.Equal(c.Env, s.Env) || c.Limits != s.Limits ||
		c.Network != sandbox.NetworkHost || !slices.Equal(c.Mounts, s.Mounts) {
		t.Fatalf("spec mapping: %+v", c)
	}
	checkLabels(t, c.Labels)
}

func checkLabels(t *testing.T, got map[string]string) {
	t.Helper()
	want := map[string]string{
		engine.LabelManaged: "true", engine.LabelOwner: "wisp/a b", engine.LabelName: "tenant.acme",
		engine.LabelBackend: "sysbox", engine.LabelUserPrefix + "team": "x",
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("label %s = %q, want %q", k, got[k], v)
		}
	}
	if !strings.HasPrefix(got[engine.LabelHolder], fmt.Sprint(os.Getpid())+"/") {
		t.Errorf("holder label %q", got[engine.LabelHolder])
	}
}

func TestCreateErrors(t *testing.T) {
	e := &sandboxtest.Engine{Errs: map[string]error{"run": errors.New("daemon gone")}}
	b := newBackend(t, e, func(c *engine.Config) { c.Properties = sandbox.NewSet[sandbox.Property]() })
	if _, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n"}); err == nil || !strings.Contains(err.Error(), "daemon gone") {
		t.Fatalf("run error: %v", err)
	}
	_, err := b.Create(bg, sandbox.Spec{Owner: "o", Name: "n", Network: sandbox.NetworkHost})
	if !errors.Is(err, sandbox.ErrUnsupported) || !strings.Contains(err.Error(), "network.host") {
		t.Fatalf("host network without the property: %v", err)
	}
}

// noAuth is an engine that can only pull anonymously.
type noAuth struct{ engine.Engine }

// ImageAuth reaches the engine for the default image only; it must be a
// complete pair and needs an AuthPuller.
func TestImageAuth(t *testing.T) {
	e := &sandboxtest.Engine{RuntimeList: []string{"sysbox-runc"}}
	auth := engine.ImageAuth{Username: "u", Password: "p"}
	b := newBackend(t, e, func(c *engine.Config) { c.ImageAuth = auth })
	if err := b.Preflight(bg); err != nil || e.Auth != auth {
		t.Fatalf("preflight: %v %+v", err, e.Auth)
	}
	base := engine.Config{Name: "s", Runtime: "r", Options: engine.Options{Engine: e, Image: "i"}}
	for name, c := range map[string]struct {
		eng  engine.Engine
		auth engine.ImageAuth
		want string
	}{
		"half":    {e, engine.ImageAuth{Username: "u"}, "both username and password"},
		"no pull": {noAuth{e}, auth, "cannot pull with credentials"},
	} {
		cfg := base
		cfg.Engine, cfg.ImageAuth = c.eng, c.auth
		if _, err := engine.New(cfg); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
