package sandbox_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/sandboxtest"
)

func props(p ...sandbox.Property) sandbox.PropertySet { return sandbox.NewSet(p...) }

func TestSetOperations(t *testing.T) {
	var zero sandbox.PropertySet
	if zero.Len() != 0 || zero.Has(sandbox.PropUserNS) || zero.String() != "{}" {
		t.Fatalf("zero set misbehaves: %v", zero)
	}
	a := props(sandbox.PropUserNS, sandbox.PropSyscallFilter)
	b := props(sandbox.PropSyscallFilter, sandbox.PropHostNetwork)
	u := a.Union(b)
	if u.Len() != 3 || a.Len() != 2 {
		t.Fatalf("union must not mutate: a=%v u=%v", a, u)
	}
	if got := a.Missing(b).String(); got != "{host_network}" {
		t.Fatalf("missing = %s", got)
	}
	if !u.Contains(a) || a.Contains(u) {
		t.Fatal("contains wrong")
	}
	if got := u.String(); got != "{host_network, syscall_filter, userns}" {
		t.Fatalf("string = %s", got)
	}
}

func TestPresets(t *testing.T) {
	cases := map[string]sandbox.PropertySet{
		"trusted":   props(),
		"hardened":  props(sandbox.PropUserNS, sandbox.PropTenantUIDIsolation, sandbox.PropSyscallFilter),
		"untrusted": props(sandbox.PropUserNS, sandbox.PropTenantUIDIsolation, sandbox.PropSyscallFilter, sandbox.PropHostKernelShielded),
		"ci-build":  props(sandbox.PropUserNS, sandbox.PropNestedDocker),
	}
	for name, want := range cases {
		got, ok := sandbox.Preset(name)
		if !ok || got.String() != want.String() {
			t.Errorf("preset %s = %v, want %v", name, got, want)
		}
	}
	if _, ok := sandbox.Preset("nope"); ok {
		t.Fatal("unknown preset must not resolve")
	}
	if got := strings.Join(sandbox.PresetNames(), ","); got != "ci-build,hardened,trusted,untrusted" {
		t.Fatalf("preset names %s", got)
	}
	if sandbox.KnownProperties().Len() != 8 {
		t.Fatalf("known properties %v", sandbox.KnownProperties())
	}
}

func TestParseRequirement(t *testing.T) {
	got, err := sandbox.ParseRequirement("hardened", " nested_docker ", "")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Has(sandbox.PropNestedDocker) || !got.Has(sandbox.PropTenantUIDIsolation) || got.Len() != 4 {
		t.Fatalf("got %v", got)
	}
	if _, err := sandbox.ParseRequirement("hardend", "usrns"); !errors.Is(err, sandbox.ErrInvalidSpec) ||
		!strings.Contains(err.Error(), "hardend") || !strings.Contains(err.Error(), "usrns") {
		t.Fatalf("typos must be rejected and named, got %v", err)
	}
	if empty, err := sandbox.ParseRequirement(); err != nil || empty.Len() != 0 {
		t.Fatalf("no requirement = empty set, got %v %v", empty, err)
	}
}

func TestRequireOnlyAdds(t *testing.T) {
	deploy, _ := sandbox.Preset("hardened")
	tenant := props(sandbox.PropHostKernelShielded)
	got := sandbox.Require(deploy, tenant, props())
	if !got.Contains(deploy) || !got.Has(sandbox.PropHostKernelShielded) {
		t.Fatalf("a level removed a property: %v", got)
	}
	if sandbox.Require().Len() != 0 {
		t.Fatal("no levels = empty")
	}
}

func newReg(t *testing.T, bs ...sandbox.Backend) *sandbox.Registry {
	t.Helper()
	r, err := sandbox.NewRegistry(bs...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRegistry(t *testing.T) {
	a := &sandboxtest.Backend{BackendName: "a"}
	r := newReg(t, a, &sandboxtest.Backend{BackendName: "b"})
	if got, ok := r.Get("a"); !ok || got != a {
		t.Fatal("get a")
	}
	if _, ok := r.Get("zz"); ok {
		t.Fatal("unknown name must miss")
	}
	if strings.Join(r.Names(), ",") != "a,b" {
		t.Fatalf("names %v", r.Names())
	}
	if err := r.Register(&sandboxtest.Backend{BackendName: "a"}); !errors.Is(err, sandbox.ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := sandbox.NewRegistry(a, a); !errors.Is(err, sandbox.ErrDuplicate) {
		t.Fatalf("duplicate in NewRegistry: %v", err)
	}
	var zero sandbox.Registry
	if err := zero.Register(a); err != nil || len(zero.Names()) != 1 {
		t.Fatalf("zero registry must be usable: %v", err)
	}
}

func TestSelect(t *testing.T) {
	hardened, _ := sandbox.Preset("hardened")
	untrusted, _ := sandbox.Preset("untrusted")
	runc := &sandboxtest.Backend{BackendName: "runc", Props: hardened.Union(props(sandbox.PropHostNetwork))}
	sysbox := &sandboxtest.Backend{BackendName: "sysbox", Props: props(sandbox.PropUserNS, sandbox.PropSyscallFilter, sandbox.PropNestedDocker)}
	kataDown := &sandboxtest.Backend{BackendName: "kata", Props: untrusted.Union(props(sandbox.PropHardwareBoundary)),
		PreflightErr: errors.New("no /dev/kvm")}
	jail := &sandboxtest.Backend{BackendName: "jail", Props: props(sandbox.PropNestedNamespaces, sandbox.PropHostNetwork)}
	reg := newReg(t, runc, sysbox, kataDown, jail)
	ciBuild, _ := sandbox.Preset("ci-build")

	cases := []struct {
		name     string
		required sandbox.PropertySet
		allow    []string
		want     string   // backend name; "" = refusal
		mention  []string // substrings the refusal must contain
	}{
		{"first match in order", hardened, []string{"runc", "sysbox"}, "runc", nil},
		{"order is preference", props(sandbox.PropUserNS), []string{"sysbox", "runc"}, "sysbox", nil},
		{"skip lacking", ciBuild, []string{"runc", "sysbox"}, "sysbox", nil},
		{"trusted takes jail", props(), []string{"jail", "runc"}, "jail", nil},
		{"never downgrade", untrusted, []string{"kata", "runc", "jail"}, "",
			[]string{"isolation_unavailable", "kata: unavailable: no /dev/kvm", "runc: missing {host_kernel_shielded}", "jail: missing"}},
		{"unlisted never used", hardened, []string{"jail"}, "", []string{"jail: missing"}},
		{"unregistered named", hardened, []string{"gvisor"}, "", []string{"gvisor: not registered"}},
		{"empty allow-list", props(), nil, "", []string{"no backend allowed"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			b, err := sandbox.Select(context.Background(), reg, c.required, c.allow)
			if c.want != "" {
				if err != nil || b.Name() != c.want {
					t.Fatalf("got %v, %v; want %s", b, err, c.want)
				}
				return
			}
			if b != nil || !errors.Is(err, sandbox.ErrIsolationUnavailable) {
				t.Fatalf("want refusal, got %v %v", b, err)
			}
			var ue *sandbox.UnavailableError
			if !errors.As(err, &ue) {
				t.Fatalf("want *UnavailableError, got %T", err)
			}
			for _, m := range c.mention {
				if !strings.Contains(err.Error(), m) {
					t.Errorf("refusal %q lacks %q", err, m)
				}
			}
		})
	}
}

func TestSpecValidate(t *testing.T) {
	ok := sandbox.Spec{Owner: "o", Name: "a-b_c.1", Mounts: []sandbox.Mount{{Source: "/srv/x", Target: "/data"}}, RootFS: sandbox.RootFS{Dir: "/img"}}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
	bad := sandbox.Spec{
		Name: strings.Repeat("x", 65), Network: "bad net", DNS: []string{"one.one"}, Image: "a b",
		Mounts: []sandbox.Mount{{Source: "rel", Target: "/"}}, RootFS: sandbox.RootFS{Dir: "/a/../b"},
		FS: sandbox.FS{TmpNoexec: true, ReadOnlyPaths: []string{"/", "etc"}}, Limits: sandbox.Limits{IO: sandbox.IOLimits{Device: "sda", ReadBps: 1}, Parent: "a/b"},
	}
	err := bad.Validate()
	if !errors.Is(err, sandbox.ErrInvalidSpec) {
		t.Fatalf("want ErrInvalidSpec, got %v", err)
	}
	for _, m := range []string{"owner is required", "name", "network", "dns", "image", "mount", "rootfs",
		"read-only path \"/\"", "read-only path \"etc\"", "tmp noexec", "io limits", "cgroup parent"} {
		if !strings.Contains(err.Error(), m) {
			t.Errorf("error %q lacks %q (every violation must be listed)", err, m)
		}
	}
	for _, n := range []string{"", "a/b", "a b"} {
		if (sandbox.Spec{Owner: "o", Name: n}).Validate() == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	named := sandbox.Spec{Owner: "o", Name: "n", Network: "gha-ci", DNS: []string{"10.0.0.1", "fd00::1"}, Image: "r:1"}
	if err := named.Validate(); err != nil || !named.Network.Named() || sandbox.NetworkHost.Named() || sandbox.Network("").Named() {
		t.Fatalf("named network: %v", err)
	}
	if (sandbox.Spec{}).EffectiveNetwork() != sandbox.NetworkNone || (sandbox.Spec{Network: sandbox.NetworkHost}).EffectiveNetwork() != sandbox.NetworkHost {
		t.Fatal("network default")
	}
	if !(sandbox.Limits{}).IsZero() || (sandbox.Limits{Pids: 1}).IsZero() {
		t.Fatal("limits IsZero")
	}
}

func TestValidHostName(t *testing.T) {
	for n, ok := range map[string]bool{"db": true, "a.b": true, "": false, ".a": false, "-a": false, "a b": false, strings.Repeat("a", 64): false} {
		if sandbox.ValidHostName(n) != ok {
			t.Errorf("ValidHostName(%q) != %v", n, ok)
		}
	}
}

func TestSpecValidateServices(t *testing.T) {
	svc := sandbox.Spec{Owner: "o", Name: "svc", Image: "redis:7", ImageInit: true, ShareNetwork: "job"}
	job := sandbox.Spec{Owner: "o", Name: "job", Hosts: []sandbox.HostEntry{{Name: "redis", Addr: "127.0.0.1"}, {Name: "db_1.x", Addr: "::1"}}}
	for _, s := range []sandbox.Spec{svc, job} {
		if err := s.Validate(); err != nil {
			t.Fatalf("%s: %v", s.Name, err)
		}
	}
	bad := []struct {
		name string
		edit func(*sandbox.Spec)
		want string
	}{
		{"init", func(s *sandbox.Spec) { s.Init = []string{"x"} }, "image init"},
		{"self", func(s *sandbox.Spec) { s.ShareNetwork = "svc" }, "share network"},
		{"name", func(s *sandbox.Spec) { s.ShareNetwork = "a b" }, "share network"},
		{"network", func(s *sandbox.Spec) { s.Network = sandbox.NetworkHost }, "share network"},
		{"dns", func(s *sandbox.Spec) { s.DNS = []string{"1.1.1.1"} }, "share network"},
		{"hosts", func(s *sandbox.Spec) { s.Hosts = job.Hosts }, "share network"},
		{"host addr", func(s *sandbox.Spec) { s.ShareNetwork, s.Hosts = "", []sandbox.HostEntry{{Name: "a", Addr: "x"}} }, "host"},
		{"host name", func(s *sandbox.Spec) { s.ShareNetwork, s.Hosts = "", []sandbox.HostEntry{{Name: "-a", Addr: "::1"}} }, "host"},
	}
	for _, c := range bad {
		s := svc
		c.edit(&s)
		if err := s.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.name, err, c.want)
		}
	}
	got := sandbox.SpecFeatures(svc)
	if !got.Has(sandbox.FeatureImageInit) || !got.Has(sandbox.FeatureNetworkShare) || got.Has(sandbox.FeatureNetworkNone) {
		t.Errorf("service features %v", got)
	}
	if got := sandbox.SpecFeatures(job); !got.Has(sandbox.FeatureHosts) || !got.Has(sandbox.FeatureNetworkNone) {
		t.Errorf("job features %v", got)
	}
}

func TestSpecFeatures(t *testing.T) {
	s := sandbox.Spec{
		RootFS: sandbox.RootFS{Dir: "/img", ReadOnly: true}, Init: []string{"x"},
		Mounts:  []sandbox.Mount{{Source: "/a", Target: "/b"}, {Source: "/c", Target: "/d", ReadOnly: true}},
		Network: sandbox.NetworkHost, Limits: sandbox.Limits{CPUMillis: 1, MemoryBytes: 1, Pids: 1, IOWeight: 10,
			IO: sandbox.IOLimits{Device: "8:0", WriteIOPS: 1}, Parent: "x.slice"},
		FS:     sandbox.FS{TmpBytes: 1, ShmBytes: 1, ReadOnlyPaths: []string{"/etc"}},
		GIDMap: []sandbox.IDMapping{{}}, Labels: map[string]string{"a": "b"}, Image: "i", DNS: []string{"1.1.1.1"},
	}
	got := sandbox.SpecFeatures(s)
	for _, f := range []sandbox.Feature{sandbox.FeatureRootFSDir, sandbox.FeatureReadOnlyRoot, sandbox.FeatureInit,
		sandbox.FeatureMounts, sandbox.FeatureReadOnlyMounts, sandbox.FeatureNetworkHost, sandbox.FeatureLimitCPU,
		sandbox.FeatureLimitMemory, sandbox.FeatureLimitPids, sandbox.FeatureLimitFloors, sandbox.FeatureLimitIO, sandbox.FeatureLimitParent,
		sandbox.FeatureTmpfs, sandbox.FeatureShm, sandbox.FeatureReadOnlyPaths, sandbox.FeatureIDMap, sandbox.FeatureLabels,
		sandbox.FeatureImage, sandbox.FeatureDNS} {
		if !got.Has(f) {
			t.Errorf("feature %s not detected", f)
		}
	}
	if got.Has(sandbox.FeatureNetworkNone) || got.Has(sandbox.FeatureNetworkNamed) {
		t.Error("host network must not report network.none or network.named")
	}
	if !sandbox.SpecFeatures(sandbox.Spec{Network: "br"}).Has(sandbox.FeatureNetworkNamed) {
		t.Error("named network not detected")
	}
	if minimal := sandbox.SpecFeatures(sandbox.Spec{}); minimal.String() != "{network.none}" {
		t.Errorf("minimal spec uses %v", minimal)
	}
	pf := sandbox.ProcessFeatures(sandbox.ProcessSpec{Stdin: strings.NewReader(""), Stderr: &strings.Builder{}, Files: map[string]string{"a": "b"}})
	if pf.Len() != 3 {
		t.Errorf("process features %v", pf)
	}
}

func TestCheckFeatures(t *testing.T) {
	have := sandbox.NewSet(sandbox.FeatureMounts)
	if err := sandbox.CheckFeatures("x", have, have); err != nil {
		t.Fatal(err)
	}
	err := sandbox.CheckFeatures("x", have, sandbox.NewSet(sandbox.FeatureMounts, sandbox.FeatureLimitPids, sandbox.FeatureIDMap))
	var ue *sandbox.UnsupportedError
	if !errors.As(err, &ue) || !errors.Is(err, sandbox.ErrUnsupported) || strings.Join(ue.Fields, ",") != "idmap,limits.pids" {
		t.Fatalf("got %v", err)
	}
	if !strings.Contains(err.Error(), `backend "x" does not support: idmap, limits.pids`) {
		t.Fatalf("message %q", err)
	}
}

func TestRejectionString(t *testing.T) {
	r := sandbox.Rejection{Backend: "b", Missing: props(sandbox.PropUserNS), Reason: "down"}
	if r.String() != "b: missing {userns}; down" {
		t.Fatalf("%q", r.String())
	}
}

func TestRunCollectsOutput(t *testing.T) {
	b := &sandboxtest.Backend{}
	sb, err := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "run"})
	if err != nil {
		t.Fatal(err)
	}
	p := sandbox.ProcessSpec{Args: []string{"sh", "-c", "echo o; echo e >&2; exit 2"}, Env: []string{"PATH=/usr/bin:/bin"}}
	res, err := sandbox.Run(context.Background(), sb, p, sandbox.RunOptions{})
	if err != nil || res.Stdout != "o\n" || res.Stderr != "e\n" || res.ExitCode != 2 {
		t.Fatalf("run = %+v, %v", res, err)
	}
	merged, err := sandbox.Run(context.Background(), sb, p, sandbox.RunOptions{MergeStderr: true})
	if err != nil || merged.Stderr != "" {
		t.Fatalf("merged = %+v, %v", merged, err)
	}
	_ = sb.Remove(context.Background())
	if _, err := sandbox.Run(context.Background(), sb, p, sandbox.RunOptions{}); !errors.Is(err, sandbox.ErrRemoved) {
		t.Fatalf("run after remove: %v", err)
	}
}

func TestRunWaitError(t *testing.T) {
	b := &sandboxtest.Backend{Handler: func(context.Context, sandbox.ProcessSpec) (sandbox.ExitStatus, error) {
		return sandbox.ExitStatus{}, errors.New("boom")
	}}
	sb, _ := b.Create(context.Background(), sandbox.Spec{Owner: "o", Name: "w"})
	if _, err := sandbox.Run(context.Background(), sb, sandbox.ProcessSpec{Args: []string{"x"}}, sandbox.RunOptions{}); err == nil {
		t.Fatal("wait error must propagate")
	}
}

// A cgroup parent is a systemd slice name or an absolute cgroup path.
func TestLimitsParent(t *testing.T) {
	for p, ok := range map[string]bool{
		"gha-runners-default.slice": true, "/sandbox/x": true, "x.slice": true,
		".slice": false, "a b.slice": false, "/": false, "/a/../b": false, "rel/x": false, "x": false,
	} {
		s := sandbox.Spec{Owner: "o", Name: "n", Limits: sandbox.Limits{Parent: p}}
		if err := s.Validate(); (err == nil) != ok {
			t.Errorf("parent %q: %v", p, err)
		}
	}
}
