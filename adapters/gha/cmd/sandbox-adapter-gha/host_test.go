package main

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/app"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/hostrun"
)

func hostConfig(t *testing.T, userns bool) *config.Config {
	t.Helper()
	c := config.Default()
	c.Run.Runtime = "host"
	c.Run.NamePrefix = "gha-"
	c.Run.Sandbox.Host = config.HostSandboxConf{Dir: t.TempDir(), Userns: userns}
	c.Volumes = config.VolumesConfig{
		config.VolShared: {HostPath: "/srv/shared", MountPath: "/mnt/shared"},
		config.VolRepo:   {HostPath: "/srv/repo", MountPath: "/mnt/repo"},
		"tools":          {HostPath: "/opt/tools", MountPath: "/tools"},
	}
	return c
}

func TestSandboxHelperMode(t *testing.T) {
	if _, ok := sandboxHelper([]string{"x", "-check"}); ok {
		t.Fatal("not helper mode")
	}
	if _, ok := sandboxHelper([]string{"x"}); ok {
		t.Fatal("no args")
	}
	// bad usage: no spec path
	if code, ok := sandboxHelper([]string{"x", helperArg}); !ok || code == 0 {
		t.Fatal(code, ok)
	}
}

// Only configured volumes, their staging mounts and job slot trees bind.
func TestAllowedBinds(t *testing.T) {
	allowed := allowedBinds(oneProfile(hostConfig(t, false)), "/run/stage")
	for p, want := range map[string]bool{
		"/srv/shared": true, "/srv/shared/x": true, "/opt/tools": true,
		"/run/stage/default-shared-abc": true, "/run/stage/other-x": false,
		"/srv/repo/.slots/gha-0123abcd": true, "/srv/repo": false, "/srv/repo/o/r": false,
		"/srv/sharedX": false, "/etc": false, "/srv/shared/../../etc": false,
	} {
		if allowed(p) != want {
			t.Errorf("%s: %v", p, !want)
		}
	}
}

func TestHostPolicy(t *testing.T) {
	c := hostConfig(t, false)
	hp := hostPolicy(oneProfile(c), "")
	if !slices.Equal(hp.Prefix, []string{"sandbox-gha."}) || hp.UnitPrefix != app.HostUnitPrefix || !hp.Slices[""] || len(hp.Sticky) != 0 {
		t.Fatalf("%+v", hp)
	}
	c.Run.Sticky.Enabled = true
	hp = hostPolicy(oneProfile(c), "x-")
	if hp.Prefix[0] != "x-gha." || !slices.Equal(hp.Sticky, []string{hostrun.StickyKey(app.Owner, app.Keep(config.DefaultProfile, c, "").Key)}) {
		t.Fatalf("%+v", hp)
	}
	r := oneProfile(c)
	r.Profiles = append(r.Profiles, config.Profile{ID: "big", Config: c})
	hp = hostPolicy(r, "")
	if !slices.Equal(hp.Prefix, []string{"sandbox-gha.", "sandbox-gha-big."}) || len(hp.Sticky) != 2 ||
		hp.Sticky[1] != hostrun.StickyKey("gha-big", "big_"+c.Name) {
		t.Fatalf("aux %+v", hp)
	}
}

func TestHostLocal(t *testing.T) {
	c := hostConfig(t, true)
	l, err := hostLocal(oneProfile(c), "/run/stage", privs{self: func() (string, error) { return "/bin/adapter", nil }})
	if err != nil || l.Slots == nil || l.Dir != c.Run.Sandbox.Host.Dir || !slices.Equal(l.Helper, []string{"/bin/adapter", helperArg}) {
		t.Fatalf("%+v %v", l, err)
	}
	if l.Slots.Block() != app.HostUsernsBlock {
		t.Fatal(l.Slots.Block())
	}
	if _, err := hostLocal(oneProfile(c), "/s", privs{self: func() (string, error) { return "", errors.New("no /proc") }}); err == nil {
		t.Fatal("self error lost")
	}
	c.Run.Sandbox.Host.Dir = "relative"
	if _, err := hostLocal(oneProfile(c), "/s", privs{}); err == nil {
		t.Fatal("relative slots dir accepted")
	}
}

// Root (or not a child): Local; a dropped child: the root parent's helper.
func TestHostOptions(t *testing.T) {
	c := hostConfig(t, true)
	d := testDeps(newEngine())
	ho, err := hostOptions(oneProfile(c), d)
	if _, local := ho.Root.(*hostrun.Local); err != nil || !local || len(ho.Checks) != 1 || ho.HostDNS == nil || !ho.Userns {
		t.Fatalf("%+v %v", ho, err)
	}
	_ = ho.Checks[0](context.Background()) // result depends on this host's /etc/subuid
	d.isChild = func() bool { return true }
	p, ch, err := privhelper.Pair()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	conn := privhelper.NewConn(ch)
	defer conn.Close()
	d.helper = func() (privhelper.Caller, bool) { return conn, true }
	if ho, err := hostOptions(oneProfile(c), d); err != nil || ho.Root != (privhelper.HostClient{C: conn, Dir: c.Run.Sandbox.Host.Dir}) {
		t.Fatalf("%+v %v", ho.Root, err)
	}
	d.helper = func() (privhelper.Caller, bool) { return nil, false }
	if _, err := hostOptions(oneProfile(c), d); err == nil || !strings.Contains(err.Error(), "fd 3") {
		t.Fatal(err)
	}
	c.Run.Sandbox.Host.Dir = "relative"
	if _, err := hostOptions(oneProfile(c), d); err == nil {
		t.Fatal("bad slots dir accepted")
	}
}

// The root parent serves host ops for runtime host, within its policy.
func TestHelperServeHost(t *testing.T) {
	c := hostConfig(t, false)
	d := deps{privs: privs{self: func() (string, error) { return "/bin/adapter", nil }}}
	serve, err := helperServe(oneProfile(c), "/s", d, nil)
	if err != nil || serve == nil {
		t.Fatal(serve == nil, err)
	}
	p, ch, err := privhelper.Pair()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- serve(p) }()
	conn := privhelper.NewConn(ch)
	hc := privhelper.HostClient{C: conn, Dir: c.Run.Sandbox.Host.Dir}
	if err := hc.MakeDirs("sandbox-gha.gha-0123abcd"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(c.Run.Sandbox.Host.Dir); err != nil {
		t.Fatal(err)
	}
	if err := hc.MakeDirs("sandbox-gha.other"); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
	_ = conn.Close()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	d.self = func() (string, error) { return "", errors.New("no /proc") }
	if _, err := helperServe(oneProfile(c), "/s", d, nil); err == nil {
		t.Fatal("self error lost")
	}
}
