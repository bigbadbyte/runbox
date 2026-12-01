package hostrun

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/engine"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
)

// DockerTarget is where the sandbox's own Docker data dir is bound.
const DockerTarget = "/var/lib/docker"

// Create implements sandbox.Backend: the image unpacked, the sandbox's
// dirs, its holder container, its root and its unit. Anything made is
// undone when a later step fails.
func (b *Backend) Create(ctx context.Context, s sandbox.Spec) (sandbox.Sandbox, error) {
	if err := sandbox.CheckSpec(b, s); err != nil {
		return nil, err
	}
	if err := b.checkSpec(s); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", sandbox.ErrInvalidSpec, Name, err)
	}
	ref := b.image(s)
	if ref != b.cfg.Image {
		if err := b.cfg.Engine.EnsureImage(ctx, ref); err != nil {
			return nil, fmt.Errorf("%s: image %s: %w", Name, ref, err)
		}
	}
	ic, err := b.rootfs(ctx, ref)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	name := b.holderName(s.Owner, s.Name)
	if err := b.cfg.Root.MakeDirs(name); err != nil {
		return nil, fmt.Errorf("%s: %w", Name, err)
	}
	id, err := b.cfg.Engine.Run(ctx, b.holder(s, ref, name))
	if err != nil {
		_ = b.cfg.Root.CleanupRoot(name)
		return nil, fmt.Errorf("%s: holder %s: %w", Name, name, err)
	}
	if err := b.start(ctx, start{s: s, name: name, id: id, ic: ic}); err != nil {
		cctx := context.WithoutCancel(ctx)
		_ = b.cfg.Root.StopUnit(b.unit(id))
		_ = b.cfg.Root.CleanupRoot(name)
		_ = b.cfg.Engine.Remove(cctx, name)
		return nil, fmt.Errorf("%s: %s: %w", Name, name, err)
	}
	return b.handle(name), nil
}

// checkSpec: what the features can't say. The parent is a systemd slice;
// kept volumes only name the Docker data (kept with the root anyway); a
// user namespace needs a named network (the holder's interface moves in).
func (b *Backend) checkSpec(s sandbox.Spec) error {
	var errs []error
	if p := s.Limits.Parent; p != "" && (!strings.HasSuffix(p, ".slice") || strings.Contains(p, "/")) {
		errs = append(errs, fmt.Errorf("cgroup parent %q must be a systemd slice", p))
	}
	for _, v := range s.Keep.Volumes {
		if v.Target != DockerTarget {
			errs = append(errs, fmt.Errorf("keep volume %s: only %s is kept (with the root)", v.Name, DockerTarget))
		}
	}
	if b.cfg.Userns && !s.EffectiveNetwork().Named() {
		errs = append(errs, errors.New("user namespace sandboxes need a named network"))
	}
	if len(s.UIDMap)+len(s.GIDMap) > 0 {
		errs = append(errs, errors.New("id maps are the root side's choice"))
	}
	return errors.Join(errs...)
}

func (b *Backend) image(s sandbox.Spec) string {
	if s.Image != "" {
		return s.Image
	}
	return b.cfg.Image
}

// holderName is unique per owner and name on the engine, and the
// sandbox's id and directory name.
func (b *Backend) holderName(owner, name string) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '_'
	}, owner)
	return b.cfg.Prefix + safe + "." + name
}

// unit is the systemd unit of the sandbox whose holder has engine id id.
func (b *Backend) unit(id string) string {
	if len(id) > 12 {
		id = id[:12]
	}
	return b.cfg.UnitPrefix + id
}

// holder is the holder container: only sleeps, nothing writable, no
// capabilities. The sandbox's Docker dir is bound read-only into it (for
// tools that look at a container's /var/lib/docker).
func (b *Backend) holder(s sandbox.Spec, ref, name string) engine.Container {
	l := map[string]string{
		engine.LabelManaged: "true", engine.LabelOwner: s.Owner, engine.LabelName: s.Name,
		engine.LabelBackend: Name, engine.LabelHolder: selfHolder(),
	}
	for k, v := range s.Labels {
		l[engine.LabelUserPrefix+k] = v
	}
	_, docker := SandboxDirs(b.dir(), name)
	return engine.Container{
		Name: name, Image: ref, Runtime: b.cfg.HolderRuntime, Init: HolderInit, Labels: l,
		Network: s.EffectiveNetwork(), DNS: s.DNS, ReadOnly: true,
		Limits:   sandbox.Limits{MemoryBytes: 32 << 20, Pids: 8},
		Mounts:   []sandbox.Mount{{Source: docker, Target: DockerTarget, ReadOnly: true}},
		Security: engine.Security{CapDrop: []string{"ALL"}},
	}
}

// dir is the Root's directory when known (Local), else DefaultDir: a
// helper-backed Root uses the frontend's configured dir, which it passes
// as Config.Dir.
func (b *Backend) dir() string {
	if b.cfg.Dir != "" {
		return b.cfg.Dir
	}
	if l, ok := b.cfg.Root.(*Local); ok {
		return l.layout().dir
	}
	return DefaultDir
}

// start is one sandbox start in progress.
type start struct {
	s        sandbox.Spec
	name, id string
	ic       engine.ImageConfig
}

// start prepares the sandbox's root and starts its unit in the holder's
// network namespace.
func (b *Backend) start(ctx context.Context, st start) error {
	pid, err := b.cfg.Engine.(engine.Pider).Pid(ctx, st.id)
	if err != nil {
		return err
	}
	sp := b.plan(st)
	rc, err := b.resolvConf(ctx, st, &sp)
	if err != nil {
		return err
	}
	if _, err := rootplan.Plan(sp); err != nil {
		return err
	}
	sticky := ""
	if st.s.Keep.Key != "" {
		sticky = StickyKey(st.s.Owner, st.s.Keep.Key)
	}
	if err := b.cfg.Root.PrepareRoot(Prepare{Sandbox: st.name, ImageID: st.ic.ID, Holder: st.id, Sticky: sticky,
		ResolvConf: rc, Hostname: st.s.Name, Spec: sp}); err != nil {
		return err
	}
	l := st.s.Limits
	return b.cfg.Root.StartUnit(UnitRequest{Sandbox: st.name, Unit: b.unit(st.id), Slice: l.Parent, NetPid: pid,
		Limits: UnitLimits{CPUMillis: l.CPUMillis, MemoryBytes: l.MemoryBytes, Pids: l.Pids, CPUShares: l.CPUShares,
			MemoryLowBytes: l.MemoryLowBytes, IOWeight: l.IOWeight}})
}

// plan is the sandbox's root: its Docker data, then the mounts (Receive:
// mounts made later propagate in); the image's env overridden by the
// spec's and the hostname; Init, else the image's entrypoint and cmd.
func (b *Backend) plan(st start) rootplan.Spec {
	root, docker := SandboxDirs(b.dir(), st.name)
	binds := []rootplan.Bind{{Source: docker, Target: DockerTarget}}
	for _, m := range st.s.Mounts {
		binds = append(binds, rootplan.Bind{Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly, Slave: m.Receive})
	}
	argv := st.s.Init
	if len(argv) == 0 {
		argv = append(append([]string(nil), st.ic.Entrypoint...), st.ic.Cmd...)
	}
	fs := st.s.FS
	return rootplan.Spec{Root: root, Hostname: st.s.Name, Binds: binds, Env: mergeEnv(st.ic.Env, st.s.Env, st.s.Name),
		Argv: argv, TmpMB: mib(fs.TmpBytes), TmpNoexec: fs.TmpNoexec, ShmMB: mib(fs.ShmBytes), RunMB: b.cfg.RunMB,
		ReadOnly: fs.ReadOnlyPaths}
}

// mib rounds a size up to MiB (0 stays 0).
func mib(n int64) int64 { return (n + 1<<20 - 1) >> 20 }

// mergeEnv: image env, then spec env, then HOSTNAME; a later key wins in
// the earlier one's place.
func mergeEnv(image, spec []string, hostname string) []string {
	m, order := map[string]string{}, []string{}
	set := func(kv string) {
		k, _, _ := strings.Cut(kv, "=")
		if _, ok := m[k]; !ok {
			order = append(order, k)
		}
		m[k] = kv
	}
	for _, kv := range image {
		set(kv)
	}
	for _, kv := range spec {
		set(kv)
	}
	set("HOSTNAME=" + hostname)
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, m[k])
	}
	return out
}
