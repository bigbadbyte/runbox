package app

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/runtime"
	"github.com/bigbadbyte/runbox/backends/confined"
	"github.com/bigbadbyte/runbox/backends/sysbox"
	"github.com/bigbadbyte/runbox/engine"
)

// Runtime is one runner.runtime: the module backend its runners run on,
// and the env the runner image's entrypoint needs for it.
type Runtime struct {
	Name    string // runner.runtime
	Backend string // module backend name
	New     func(BackendOptions) (Backend, error)
	Env     []string
	Caps    runtime.Capabilities // only what the adapter has ported
	// Tune adjusts Caps to a config (nil: static), e.g. runtime host's
	// isolation with runner.sandbox.host.userns.
	Tune func(*config.Config, *runtime.Capabilities)
}

// Backend is a runtime's module backend; Reset drops kept runner state
// (runner.sticky).
type Backend interface {
	sandbox.Backend
	Resetter
}

// BackendOptions are what every runtime's backend is built from: the
// engine's options, and runtime host's root side and settings.
type BackendOptions struct {
	Engine engine.Options
	Host   HostOptions
}

// engineRuntime adapts an engine driver constructor.
func engineRuntime(f func(engine.Options) (*engine.Backend, error)) func(BackendOptions) (Backend, error) {
	return func(o BackendOptions) (Backend, error) { return f(o.Engine) }
}

// EnvConfined tells the runner image's entrypoint it runs confined
// (gha-scaleset's docker.EnvConfined): delegate cgroups, re-protect /proc.
const EnvConfined = "GHA_RUNNER_CONFINED"

// dockerCaps are the features every engine runtime has here.
var dockerCaps = runtime.Capabilities{
	HostKernel: true, NestedDocker: true,
	Floors:   true, // app.Floors, via the hub's Prepare
	IOLimits: true, // app.IOLimits on the disk of /var/lib/docker
	// volumes.shared and extra volumes (app.StartMounts); noexec, nosuid
	// and nodev through staging mounts the root phase makes.
	StartVolumes: true, NoexecVolumes: true,
	// runner.resources.max/min.diskMB: a loop-mounted image per runner
	// (rundisk), made by the root helper; admission books min.diskMB.
	DiskCap: true,
	// volumes with source.clone: per-runner clones made by the root side
	// (clonemgr, through the root helper with user:), bound by name.
	ClonedVolumes: true,
	// runner.sticky: the root filesystem committed on removal, Docker
	// data in a named volume (app.Keep; the module's Spec.Keep).
	Sticky: true,
}

// Runtimes are the runtimes this build runs, in gha-scaleset's order. A
// new runtime is one entry here.
var Runtimes = []Runtime{
	{Name: "sysbox-runc", Backend: sysbox.Name, New: engineRuntime(sysbox.New), Caps: with(dockerCaps, func(c *runtime.Capabilities) {
		c.Isolation = runtime.IsolationContainerUserns
		// volumes.repo and volumes.workflow: receiving slots (app.prepare),
		// attached ID-mapped into the runner's user namespace by the root
		// helper (jobvol, privhelper).
		c.LiveVolumes = true
	})},
	// runc (rfc GHA-017): no user namespace, so no per-job volumes; nested
	// namespaces (bwrap) work. Root inside is root outside: trusted jobs
	// only, behind root runner.allowedRuntimes.
	{Name: "runc", Backend: confined.Name, New: engineRuntime(confined.New), Env: []string{EnvConfined + "=1"},
		Caps: with(dockerCaps, func(c *runtime.Capabilities) {
			c.Isolation, c.NestedNamespaces = runtime.IsolationContainer, true
		})},
	hostRuntime,
}

func with(c runtime.Capabilities, f func(*runtime.Capabilities)) runtime.Capabilities {
	f(&c)
	return c
}

func init() {
	for _, r := range Runtimes {
		runtime.Register(r.Name, r.Caps)
	}
}

// RuntimeOf returns the runtime named by runner.runtime.
func RuntimeOf(name string) (Runtime, error) {
	i := slices.IndexFunc(Runtimes, func(r Runtime) bool { return r.Name == name })
	if i < 0 {
		return Runtime{}, fmt.Errorf("runner.runtime %q is not built in", name)
	}
	return Runtimes[i], nil
}

// RuntimeFor is c's runner.runtime with its capabilities as configured.
func RuntimeFor(c *config.Config) (Runtime, error) {
	r, err := RuntimeOf(c.Run.Runtime)
	if err == nil && r.Tune != nil {
		r.Tune(c, &r.Caps)
	}
	return r, err
}

// Confinement names how a runtime's jobs are kept off the host
// (gha-scaleset's): userns, container, sandbox, vm.
func Confinement(c runtime.Capabilities) string {
	switch c.Isolation {
	case runtime.IsolationContainerUserns:
		return "userns"
	case runtime.IsolationContainer:
		return "container"
	case runtime.IsolationProcess:
		return "sandbox"
	case runtime.IsolationVM:
		return "vm"
	}
	return "none"
}

// WarnEscapable logs gha-scaleset's warning for a runtime a job can
// deliberately escape (root inside is root outside).
func WarnEscapable(log *slog.Logger, r Runtime) {
	if c := Confinement(r.Caps); c != "userns" && c != "vm" {
		log.Warn("runners of this profile are NOT isolated from the host like sysbox-runc runners: protected from accidents, but a job "+
			"can deliberately escape (no user namespace). Trusted jobs only (root runner.allowedRuntimes acknowledges it)",
			"runtime", r.Name, "confinement", c)
	}
}

// Labels runner images declare (gha-scaleset's; SetLabelPrefix moves them).
var (
	LabelContract = "io.bbb.gha-scaleset.contract" // CI contract, e.g. github/v1
	LabelRuntimes = "io.bbb.gha-scaleset.runtimes" // e.g. "sysbox-runc,runc"; missing = sysbox-runc only
	// LabelRunnerVersion is the runner image's version; images without it
	// fall back to LabelOCIVersion (gha-scaleset imageinfo.go).
	LabelRunnerVersion = "io.bbb.gha-scaleset.runner-version"
)

// LabelOCIVersion is the standard image version label.
const LabelOCIVersion = "org.opencontainers.image.version"

// SetLabelPrefix sets the image labels to <p>contract, <p>runtimes and
// <p>runner-version (RFC 002: a CI profile's own). Set once at startup.
// LabelGHAScalesetManaged stays: the switch guard looks for gha-scaleset's.
func SetLabelPrefix(p string) {
	LabelContract, LabelRuntimes, LabelRunnerVersion = p+"contract", p+"runtimes", p+"runner-version"
}

// ImageInspector reads a local image's labels (engine.Keeper's ImageInfo).
type ImageInspector interface {
	ImageInfo(ctx context.Context, ref string) (id string, labels map[string]string, err error)
}

// ImageVersion reads an image's version label through ii ("" when the
// image has none or can't be inspected): scaler.Options.ImageVersion.
func ImageVersion(ii ImageInspector) func(ctx context.Context, ref string) string {
	return func(ctx context.Context, ref string) string {
		_, labels, err := ii.ImageInfo(ctx, ref)
		if err != nil {
			return ""
		}
		if v := labels[LabelRunnerVersion]; v != "" {
			return v
		}
		return labels[LabelOCIVersion]
	}
}

// CheckImage is gha-scaleset's preflight of the runner image: it declares
// the driver's contract (or none) and, for any runtime but sysbox-runc,
// lists the runtime in LabelRuntimes.
func CheckImage(ctx context.Context, ii ImageInspector, img, rt, contract string) error {
	_, labels, err := ii.ImageInfo(ctx, img)
	if err != nil {
		return fmt.Errorf("inspect %s: %w", img, err)
	}
	if got := labels[LabelContract]; got != "" && got != contract {
		return fmt.Errorf("runner image %s implements %q, but the driver needs %q", img, got, contract)
	}
	if rt == "sysbox-runc" {
		return nil
	}
	have := "sysbox-runc"
	if labels[LabelRuntimes] != "" {
		have = labels[LabelRuntimes]
	}
	for r := range strings.SplitSeq(have, ",") {
		if strings.TrimSpace(r) == rt {
			return nil
		}
	}
	return fmt.Errorf("runner image %s supports runtimes %q (label %s), not %q; use a runner image that supports it (>= the gha-scaleset release that added it)",
		img, have, LabelRuntimes, rt)
}
