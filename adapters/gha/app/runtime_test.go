package app

import (
	"bytes"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/runtime"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

func TestRuntimeOf(t *testing.T) {
	rt, err := RuntimeOf("runc")
	if err != nil || rt.Backend != "confined" || rt.Caps.LiveVolumes || !rt.Caps.NestedNamespaces {
		t.Fatalf("runc: %+v %v", rt, err)
	}
	if _, err := RuntimeOf("kata"); err == nil {
		t.Fatal("kata is not built in")
	}
	if c, ok := runtime.CapabilitiesOf("runc"); !ok || c.Isolation != runtime.IsolationContainer {
		t.Fatalf("runc not registered: %+v", c)
	}
}

func TestConfinement(t *testing.T) {
	for iso, want := range map[runtime.Isolation]string{
		runtime.IsolationContainerUserns: "userns", runtime.IsolationContainer: "container",
		runtime.IsolationProcess: "sandbox", runtime.IsolationVM: "vm", "": "none",
	} {
		if got := Confinement(runtime.Capabilities{Isolation: iso}); got != want {
			t.Errorf("%q: %s, want %s", iso, got, want)
		}
	}
}

// Only runtimes without a user namespace or VM get the warning.
func TestWarnEscapable(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	WarnEscapable(log, Runtimes[0])
	if buf.Len() != 0 {
		t.Fatalf("sysbox warned: %s", buf.String())
	}
	runc, _ := RuntimeOf("runc")
	WarnEscapable(log, runc)
	if !strings.Contains(buf.String(), "NOT isolated from the host") || !strings.Contains(buf.String(), "confinement=container") {
		t.Fatalf("no warning: %s", buf.String())
	}
}

// The runner version label wins over the OCI one; none, or no image, is "".
func TestImageVersion(t *testing.T) {
	e := &sandboxtest.Engine{}
	e.PutImage("both", sandboxtest.Image{ID: "1", Labels: map[string]string{LabelRunnerVersion: "0.21.1", LabelOCIVersion: "x"}})
	e.PutImage("oci", sandboxtest.Image{ID: "2", Labels: map[string]string{LabelOCIVersion: "0.20.0"}})
	e.PutImage("none", sandboxtest.Image{ID: "3"})
	v := ImageVersion(e)
	for ref, want := range map[string]string{"both": "0.21.1", "oci": "0.20.0", "none": "", "missing": ""} {
		if got := v(bg, ref); got != want {
			t.Errorf("%s: %q, want %q", ref, got, want)
		}
	}
}

func TestCheckImage(t *testing.T) {
	e := &sandboxtest.Engine{}
	e.PutImage("plain", sandboxtest.Image{ID: "1"})
	e.PutImage("other", sandboxtest.Image{ID: "2", Labels: map[string]string{LabelContract: "gitlab/v1"}})
	e.PutImage("runc", sandboxtest.Image{ID: "3", Labels: map[string]string{LabelContract: "github/v1", LabelRuntimes: "sysbox-runc, runc"}})
	for _, tc := range []struct {
		img, rt, err string
	}{
		{"plain", "sysbox-runc", ""},
		{"plain", "runc", `supports runtimes "sysbox-runc"`},
		{"other", "sysbox-runc", `implements "gitlab/v1"`},
		{"runc", "runc", ""},
		{"runc", "host", `not "host"`},
		{"missing", "sysbox-runc", "inspect missing"},
	} {
		err := CheckImage(bg, e, tc.img, tc.rt, "github/v1")
		if (tc.err == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s/%s: %v, want %q", tc.img, tc.rt, err, tc.err)
		}
	}
	e.Errs = map[string]error{"imageinfo": errors.New("down")}
	if err := CheckImage(bg, e, "plain", "sysbox-runc", "github/v1"); err == nil {
		t.Fatal("inspect error lost")
	}
}

// The profile runs on its runtime's backend and adopts the others' runners;
// runc runners get the confine env.
func TestHubConfigRuntime(t *testing.T) {
	reg, err := sandbox.NewRegistry(&sandboxtest.Backend{BackendName: "sysbox"}, &sandboxtest.Backend{BackendName: "confined"})
	if err != nil {
		t.Fatal(err)
	}
	runc, _ := RuntimeOf("runc")
	p := hubCfg(testConfig(t), reg, runc, RunnerHost{}).Profiles[Profile]
	if !slices.Equal(p.Backends, []string{"confined"}) || !slices.Equal(p.Adopts, []string{"sysbox"}) {
		t.Fatalf("backends %v adopts %v", p.Backends, p.Adopts)
	}
	var s sandbox.Spec
	if err := p.Prepare(bg, hub.Resolved{}, &s); err != nil || !slices.Contains(s.Env, EnvConfined+"=1") {
		t.Fatalf("env %v: %v", s.Env, err)
	}
	if a := hubCfg(testConfig(t), nil, runc, RunnerHost{}).Profiles[Profile].Adopts; a != nil {
		t.Fatalf("nil registry adopts %v", a)
	}
}
