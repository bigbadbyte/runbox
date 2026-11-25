package kata

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/sandboxtest"
)

func TestContract(t *testing.T) { sandboxtest.Contract(t, sandboxtest.EngineHarness(New)) }

func TestProperties(t *testing.T) {
	if !Properties.Contains(sandbox.NewSet(sandbox.PropHardwareBoundary, sandbox.PropHostKernelShielded)) || Properties.Has(sandbox.PropHostNetwork) {
		t.Fatalf("properties: %s", Properties)
	}
}

func TestPreflightNeedsKVM(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "kvm")
	_ = os.WriteFile(file, nil, 0o600)
	old := kvmDevice
	t.Cleanup(func() { kvmDevice = old })
	e := &sandboxtest.Engine{RuntimeList: []string{Runtime}}
	b, err := New(sandboxtestOptions(e, dir))
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]string{
		filepath.Join(dir, "none"):          "missing",
		file:                                "not a character device",
		filepath.Join(file, "under-a-file"): "not a directory",
	}
	for dev, want := range cases {
		kvmDevice = dev
		if err := b.Preflight(context.Background()); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", dev, err)
		}
	}
	kvmDevice = "/dev/null" // a character device stands in for /dev/kvm
	if err := b.Preflight(context.Background()); err != nil {
		t.Fatalf("char device: %v", err)
	}
}

func sandboxtestOptions(e *sandboxtest.Engine, dir string) engine.Options {
	return engine.Options{Engine: e, Image: "test:1", StateDir: dir}
}
