package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/hub"
)

// gha-scaleset's floors: 1024 shares and 100 IO weight per CPU (bounded),
// memory.low = min.memoryMB, 0.1 CPU when only a memory min is set, and no
// IO weight without BFQ.
func TestFloors(t *testing.T) {
	res := func(cpus float64, mem int64) config.Resources {
		return config.Resources{Min: config.ResourceMin{CPUs: cpus, MemoryMB: mem}}
	}
	for name, tc := range map[string]struct {
		r    config.Resources
		bfq  bool
		want sandbox.Limits
	}{
		"none":     {res(0, 0), true, sandbox.Limits{}},
		"cpus":     {res(2, 0), true, sandbox.Limits{CPUShares: 2048, IOWeight: 200}},
		"no bfq":   {res(2, 0), false, sandbox.Limits{CPUShares: 2048}},
		"tiny":     {res(0.001, 0), true, sandbox.Limits{CPUShares: 2, IOWeight: 10}},
		"huge":     {res(64, 0), true, sandbox.Limits{CPUShares: 65536, IOWeight: 1000}},
		"mem only": {res(0, 512), true, sandbox.Limits{CPUShares: 102, IOWeight: 10, MemoryLowBytes: 512 << 20}},
	} {
		if got := Floors(tc.r, tc.bfq); got != tc.want {
			t.Errorf("%s: %+v, want %+v", name, got, tc.want)
		}
	}
}

func TestBFQAvailable(t *testing.T) {
	old := SysBlock
	defer func() { SysBlock = old }()
	SysBlock = t.TempDir()
	write := func(dev, sched string) {
		d := filepath.Join(SysBlock, dev, "queue")
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "scheduler"), []byte(sched), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("sda", "[mq-deadline] kyber bfq none\n")
	if BFQAvailable() {
		t.Fatal("bfq listed but not active")
	}
	write("sdb", "mq-deadline kyber [bfq] none\n")
	if !BFQAvailable() {
		t.Fatal("bfq active on sdb")
	}
}

// The floors reach the sandbox spec next to the profile's limits.
func TestPrepareSetsFloors(t *testing.T) {
	c := admCfg(t, "runner: {resources: {min: {cpus: 1, memoryMB: 256}}}\nhost: {capacity: {cpus: 8, memoryMB: 4096}}\n")
	p := HubConfig(c, nil, Runtimes[0], RunnerHost{}).Profiles[Profile]
	s := sandbox.Spec{Limits: sandbox.Limits{CPUMillis: 4000}}
	if err := p.Prepare(bg, hub.Resolved{}, &s); err != nil {
		t.Fatal(err)
	}
	if s.Limits.CPUMillis != 4000 || s.Limits.CPUShares != 1024 || s.Limits.MemoryLowBytes != 256<<20 {
		t.Fatalf("limits %+v", s.Limits)
	}
}

// runner.registryMirror reaches the runner's dockerd before GHA_RUNNER_DNS
// (gha-scaleset's env order).
func TestPrepareMirrorEnv(t *testing.T) {
	c := admCfg(t, "runner: {registryMirror: 'http://10.213.0.1:5000'}\n")
	p := HubConfig(c, nil, Runtimes[0], RunnerHost{DNS: []string{"10.213.0.1"}}).Profiles[Profile]
	var s sandbox.Spec
	if err := p.Prepare(bg, hub.Resolved{}, &s); err != nil {
		t.Fatal(err)
	}
	if len(s.Env) != 2 || s.Env[0] != "DOCKERD_REGISTRY_MIRROR=http://10.213.0.1:5000" || s.Env[1] != "GHA_RUNNER_DNS=10.213.0.1" {
		t.Fatalf("env %v", s.Env)
	}
}

// runner.sandbox reaches the runner spec as the module's FS settings.
func TestPrepareSandboxFS(t *testing.T) {
	c := admCfg(t, "runner: {sandbox: {tmpMB: 512, tmpNoexec: true, shmMB: 256, readOnly: [/etc/ssl]}}\n")
	p := HubConfig(c, nil, Runtimes[0], RunnerHost{}).Profiles[Profile]
	var s sandbox.Spec
	if err := p.Prepare(bg, hub.Resolved{}, &s); err != nil {
		t.Fatal(err)
	}
	f := s.FS
	if f.TmpBytes != 512<<20 || !f.TmpNoexec || f.ShmBytes != 256<<20 || len(f.ReadOnlyPaths) != 1 || f.ReadOnlyPaths[0] != "/etc/ssl" {
		t.Fatalf("fs %+v", f)
	}
}
