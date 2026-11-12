package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/resources"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/runtime/host/sandbox"
)

// Unit is one host runner's transient systemd service.
type Unit struct {
	Name   string // unit name without .service
	Slice  string // profile slice ("" = system.slice)
	NetPid int    // join this process's network namespace (the holder)
	Argv   []string
	Limits runtime.ResourceLimits
}

// layout: a runner's directories under runnerDir(name).
type layout struct{ dir string }

func (l layout) upper() string  { return filepath.Join(l.dir, "upper") }
func (l layout) work() string   { return filepath.Join(l.dir, "work") }
func (l layout) merged() string { return filepath.Join(l.dir, "merged") }
func (l layout) docker() string { return filepath.Join(l.dir, "docker") } // the runner's own Docker data
func (l layout) spec() string   { return filepath.Join(l.dir, "sandbox.json") }

// Start implements runtime.Lifecycle: holder, root, unit.
func (b *Backend) Start(ctx context.Context, s runtime.RunnerSpec) (runtime.Handle, error) {
	eng, im, err := b.eng()
	if err != nil {
		return runtime.Handle{}, err
	}
	lower, meta, err := b.rootfs(ctx, im, s.Image)
	if err != nil {
		return runtime.Handle{}, err
	}
	l := layout{runnerDir(s.Name)}
	if err := b.prepareRoot(l, lower); err != nil {
		b.cleanRoot(l)
		return runtime.Handle{}, err
	}
	id, err := eng.StartHolder(ctx, Name, s, l.docker())
	if err != nil {
		b.cleanRoot(l)
		return runtime.Handle{}, err
	}
	h := runtime.Handle{Backend: Name, ID: id}
	_ = os.WriteFile(filepath.Join(l.dir, "holder"), []byte(id+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(l.dir, "lower"), []byte(lower+"\n"), 0o600) // rootfs pruning
	if err := b.startUnit(ctx, start{eng: eng, im: im, h: h, s: s, l: l, meta: meta}); err != nil {
		_ = eng.Remove(context.WithoutCancel(ctx), id, s.Owner)
		b.cleanRoot(l)
		return runtime.Handle{}, err
	}
	return h, nil
}

// prepareRoot creates the runner's dirs and mounts its overlay root.
func (b *Backend) prepareRoot(l layout, lower string) error {
	for _, d := range []string{Dir, filepath.Dir(l.dir), l.dir} {
		if err := os.MkdirAll(d, 0o711); err != nil { // traversable, not listable
			return err
		}
		_ = os.Chmod(d, 0o711)
	}
	// the overlay root takes the upper's mode: / must be listable (0755)
	for d, mode := range map[string]os.FileMode{l.upper(): 0o755, l.work(): 0o700, l.merged(): 0o755, l.docker(): 0o710} {
		if err := os.MkdirAll(d, mode); err != nil {
			return err
		}
		if err := os.Chmod(d, mode); err != nil {
			return err
		}
	}
	return b.sys.MountOverlay(lower, l.upper(), l.work(), l.merged())
}

// start is one runner start in progress.
type start struct {
	eng  Engine
	im   Images
	h    runtime.Handle
	s    runtime.RunnerSpec
	l    layout
	meta imageMeta
}

// startUnit writes the sandbox spec and starts the runner's unit in the
// holder's network namespace.
func (b *Backend) startUnit(ctx context.Context, st start) error {
	eng, im, h, s, l, meta := st.eng, st.im, st.h, st.s, st.l, st.meta
	pid, err := eng.Pid(ctx, h.ID)
	if err != nil {
		return err
	}
	if rc, err := im.ResolvConf(ctx, h.ID); err == nil {
		_ = os.WriteFile(filepath.Join(l.merged(), "etc", "resolv.conf"), rc, 0o644)
	}
	_ = os.WriteFile(filepath.Join(l.merged(), "etc", "hostname"), []byte(s.Name+"\n"), 0o644)
	sp := sandbox.Spec{Root: l.merged(), Hostname: s.Name, Binds: binds(s, l), Env: env(meta.Env, s), Argv: meta.Entrypoint}
	if _, err := sandbox.Plan(sp); err != nil {
		return err
	}
	b2, _ := json.Marshal(sp)
	if err := os.WriteFile(l.spec(), b2, 0o600); err != nil {
		return err
	}
	_, err = b.sys.StartUnit(Unit{Name: resources.HostUnit(h.ID), Slice: s.Slice, NetPid: pid,
		Argv: []string{b.self, HelperArg, l.spec()}, Limits: s.ResourceLimits})
	return err
}

// HelperArg is the first argument of this binary in sandbox-helper mode.
const HelperArg = "host-runner-sandbox"

// binds: the runner's own Docker data, then volumes, then job slots
// (slave: per-job volumes attached later propagate in).
func binds(s runtime.RunnerSpec, l layout) []sandbox.Bind {
	out := []sandbox.Bind{{Source: l.docker(), Target: "/var/lib/docker"}}
	for _, m := range s.Mounts {
		out = append(out, sandbox.Bind{Source: m.Source, Target: m.Target, ReadOnly: m.ReadOnly})
	}
	for _, js := range s.JobSlots {
		out = append(out, sandbox.Bind{Source: js.Slot, Target: js.Mount, Slave: true})
	}
	return out
}

// env: the image's environment, overridden by the runner env (the same a
// runner container gets) and the hostname.
func env(image []string, s runtime.RunnerSpec) []string {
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
	for _, kv := range runtime.RunnerEnv(s) {
		set(kv)
	}
	set("HOSTNAME=" + s.Name)
	set(envConfined + "=1") // the image delegates cgroups and re-protects /proc (as for runc)
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, m[k])
	}
	return out
}

// Wait implements runtime.Lifecycle: until the runner's unit ends.
func (b *Backend) Wait(ctx context.Context, h runtime.Handle) error {
	unit := resources.HostUnit(h.ID)
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for b.sys.UnitActive(unit) {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// Remove implements runtime.Lifecycle: refuses runners of other owners
// (the holder carries the owner label), stops the unit, unmounts and
// deletes the root, removes the holder.
func (b *Backend) Remove(ctx context.Context, h runtime.Handle, owner string) error {
	eng, _, err := b.eng()
	if err != nil {
		return err
	}
	name, exists, err := eng.Owned(ctx, h.ID, owner)
	if err != nil || !exists {
		return err
	}
	if err := b.sys.StopUnit(resources.HostUnit(h.ID)); err != nil {
		return err
	}
	if err := b.cleanRoot(layout{runnerDir(name)}); err != nil {
		return err
	}
	return eng.Remove(ctx, h.ID, owner)
}

// cleanRoot unmounts and deletes a runner's directory.
func (b *Backend) cleanRoot(l layout) error {
	if err := b.sys.Unmount(l.merged()); err != nil {
		return fmt.Errorf("unmount %s: %w", l.merged(), err)
	}
	if !strings.HasPrefix(l.dir, filepath.Join(Dir, "runners")+"/") {
		return errors.New("refusing to delete " + l.dir)
	}
	return os.RemoveAll(l.dir)
}

// List implements runtime.Inventory: this owner's holders.
func (b *Backend) List(ctx context.Context, owner string) ([]runtime.Container, error) {
	eng, _, err := b.eng()
	if err != nil {
		return nil, err
	}
	cs, err := eng.List(ctx, owner)
	out := cs[:0]
	for _, c := range cs {
		if c.Backend == Name {
			c.Running = c.Running && b.sys.UnitActive(resources.HostUnit(c.ID))
			out = append(out, c)
		}
	}
	return out, err
}

// CountManaged implements runtime.Inventory. Host runners' holders are
// managed Docker containers, counted in the shared "docker" scope by the
// Docker backends; a host-only daemon counts them here.
func (b *Backend) CountManaged(ctx context.Context) (int, error) {
	eng, _, err := b.eng()
	if err != nil {
		return 0, err
	}
	if c, ok := eng.(interface {
		CountManaged(context.Context) (int, error)
	}); ok {
		return c.CountManaged(ctx)
	}
	return 0, nil
}

// Pid implements runtime.PidSource: the holder's init (its network
// namespace is the runner's: per-runner network metrics).
func (b *Backend) Pid(ctx context.Context, h runtime.Handle) (int, error) {
	eng, _, err := b.eng()
	if err != nil {
		return 0, err
	}
	return eng.Pid(ctx, h.ID)
}

// Addr implements runtime.Addresser: the holder's address.
func (b *Backend) Addr(ctx context.Context, h runtime.Handle, network string) (netip.Addr, error) {
	eng, _, err := b.eng()
	if err != nil {
		return netip.Addr{}, err
	}
	return eng.ContainerIP(ctx, h.ID, network)
}

// ReadFile implements runtime.FileReader: from the runner's root.
func (b *Backend) ReadFile(_ context.Context, h runtime.Handle, path string) ([]byte, error) {
	name, err := b.nameOf(h)
	if err != nil {
		return nil, err
	}
	l := layout{runnerDir(name)}
	return os.ReadFile(filepath.Join(l.merged(), filepath.Clean("/"+path)))
}

// nameOf: the runner whose directory records holder h (written at Start).
func (b *Backend) nameOf(h runtime.Handle) (string, error) {
	es, err := os.ReadDir(filepath.Join(Dir, "runners"))
	if err != nil {
		return "", err
	}
	for _, e := range es {
		if b2, err := os.ReadFile(filepath.Join(Dir, "runners", e.Name(), "holder")); err == nil && strings.TrimSpace(string(b2)) == h.ID {
			return e.Name(), nil
		}
	}
	return "", fmt.Errorf("host runner %s: %w", h.ID, runtime.ErrNotFound)
}

// Compile-time checks.
var (
	_ runtime.Backend    = (*Backend)(nil)
	_ runtime.PidSource  = (*Backend)(nil)
	_ runtime.Addresser  = (*Backend)(nil)
	_ runtime.FileReader = (*Backend)(nil)
)
