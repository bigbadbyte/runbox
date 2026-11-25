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

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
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
	s.Init, s.Name = []string{"/agent"}, "agent"
	if _, err := b.Create(bg, s); err != nil || !slices.Equal(e.Runs()[1].Init, []string{"/agent"}) {
		t.Fatalf("init: %v", err)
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
