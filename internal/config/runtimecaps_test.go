package config

import (
	"os"
	"strings"
	"testing"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
)

// withBackend makes runner.runtime "bare" resolve to caps for one test.
func withBackend(t *testing.T, caps runtime.Capabilities) {
	t.Helper()
	old := capabilitiesOf
	capabilitiesOf = func(n string) (runtime.Capabilities, bool) {
		if n == "bare" {
			return caps, true
		}
		return old(n)
	}
	t.Cleanup(func() { capabilitiesOf = old })
}

func resolveBody(t *testing.T, caps Capabilities, body string) error {
	t.Helper()
	c := Default()
	if err := LoadFile(c, write(t, volBase+body)); err != nil {
		return err
	}
	_, err := ResolveFor(caps, c, nil, nil)
	return err
}

func TestRuntimeEnumAndUnknownName(t *testing.T) {
	if got := runtime.Names(); len(got) != 1 || got[0] != "sysbox-runc" {
		t.Fatalf("registered backends %v, want [sysbox-runc]", got)
	}
	err := resolveBody(t, CapabilitiesFor("linux"), "runner: {runtime: kata}\n")
	if err == nil || !strings.Contains(err.Error(), `runner.runtime: "kata" is not one of sysbox-runc`) {
		t.Fatalf("unknown runtime: %v", err)
	}
	if err := resolveBody(t, CapabilitiesFor("linux"), "runner: {runtime: sysbox-runc}\n"); err != nil {
		t.Fatalf("sysbox-runc: %v", err)
	}
	var o option
	for _, x := range options {
		if x.key == "runner.runtime" {
			o = x
		}
	}
	if e := o.choiceList(); len(e) != 1 || e[0] != "sysbox-runc" || o.schema()["enum"] == nil {
		t.Fatalf("runner.runtime enum %v", e)
	}
}

func TestBackendCapabilityRejections(t *testing.T) {
	full := runtime.Capabilities{LiveVolumes: true, StartVolumes: true, NoexecVolumes: true, DiskCap: true, Floors: true, IOLimits: true}
	linux := CapabilitiesFor("linux")
	for _, tc := range []struct {
		name string
		off  func(*runtime.Capabilities)
		body string
		want string
	}{
		{"live", func(c *runtime.Capabilities) { c.LiveVolumes = false }, "volumes: {repo: {hostPath: /srv/r}}\n",
			"volumes.repo: per-job volumes are not supported by runtime bare"},
		{"start", func(c *runtime.Capabilities) { c.StartVolumes = false }, "volumes: {shared: {hostPath: /srv/s}}\n",
			"volumes.shared: host volumes are not supported by runtime bare"},
		{"noexec", func(c *runtime.Capabilities) { c.NoexecVolumes = false }, "volumes: {data: {hostPath: /opt/d, mountPath: /mnt/d, mode: rw}}\n",
			"volumes.data.mode: noexec/nosuid/nodev volumes are not supported by runtime bare"},
		{"disk", func(c *runtime.Capabilities) { c.DiskCap = false }, "runner: {runtime: bare, resources: {max: {diskMB: 2048}}}\n",
			"runner.resources.max.diskMB: a runner disk cap is not supported by runtime bare"},
		{"floors", func(c *runtime.Capabilities) { c.Floors = false }, "runner: {runtime: bare, resources: {min: {cpus: 1}}}\n",
			"runner.resources.min: resource floors are not supported by runtime bare"},
		{"io", func(c *runtime.Capabilities) { c.IOLimits = false }, "runner: {runtime: bare, resources: {max: {ioReadMBps: 10}}}\n",
			"runner.resources.max.io*: IO limits are not supported by runtime bare"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			caps := full
			withBackend(t, caps)
			body := tc.body
			if !strings.HasPrefix(body, "runner:") {
				body = "runner: {runtime: bare}\n" + body
			}
			if err := resolveBody(t, linux, body); err != nil {
				t.Fatalf("full caps rejected: %v", err)
			}
			tc.off(&caps)
			withBackend(t, caps)
			err := resolveBody(t, linux, body)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("got %v, want %q", err, tc.want)
			}
		})
	}
}

func TestBackendChecksDeferToOS(t *testing.T) {
	// macOS lacks per-job volumes and staging itself: only the OS message.
	withBackend(t, runtime.Capabilities{StartVolumes: true})
	err := resolveBody(t, CapabilitiesFor("darwin"), "runner: {runtime: bare}\nvolumes: {repo: {hostPath: /srv/r}}\n")
	if err == nil || strings.Contains(err.Error(), "runtime bare") || !strings.Contains(err.Error(), "not supported on darwin") {
		t.Fatalf("got %v", err)
	}
}

func TestRuntimeNameWithEmptyRegistry(t *testing.T) {
	old := capabilitiesOf
	capabilitiesOf = func(string) (runtime.Capabilities, bool) { return runtime.Capabilities{}, false }
	t.Cleanup(func() { capabilitiesOf = old })
	if err := checkRuntimeName("x"); err == nil || !strings.Contains(err.Error(), "runner.runtime") {
		t.Fatalf("got %v", err)
	}
}

func TestRuntimesHelp(t *testing.T) {
	h := RuntimesHelp()
	for _, w := range []string{"Runtimes (runner.runtime):", "sysbox-runc: isolation container+userns", "nested namespaces (bwrap) NO", "per-job volumes yes"} {
		if !strings.Contains(h, w) {
			t.Errorf("runtimes help lacks %q:\n%s", w, h)
		}
	}
}

func TestReadmeRuntimesTableUpToDate(t *testing.T) {
	b, err := os.ReadFile("../../README.md")
	if err != nil {
		t.Fatal(err)
	}
	const begin, end = "<!-- runtimes:begin -->\n", "<!-- runtimes:end -->"
	s := string(b)
	i, j := strings.Index(s, begin), strings.Index(s, end)
	if i < 0 || j < i {
		t.Fatal("README.md lacks the runtimes markers")
	}
	want := RuntimesMarkdown()
	if got := s[i+len(begin) : j]; got != want {
		if os.Getenv("UPDATE_README") != "" {
			if err := os.WriteFile("../../README.md", []byte(s[:i+len(begin)]+want+s[j:]), 0o644); err != nil {
				t.Fatal(err)
			}
			return
		}
		t.Fatalf("README.md runtimes table is stale (UPDATE_README=1 go test ./internal/config -run Readme):\n%s", want)
	}
}
