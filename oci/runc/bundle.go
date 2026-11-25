package runc

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// mount is syscall.Mount; tests replace it so provisioning runs without root.
var mount = syscall.Mount

// pseudoDirs are the mount points of the pseudo-filesystems in a root
// without an image.
var pseudoDirs = []string{"proc", "dev", "sys", "tmp", "dev/pts", "dev/shm", "dev/mqueue"}

// provision creates the bundle: a private tmpfs over the bundle directory,
// the root (image overlay or empty root for host binds) and config.json. On
// error the mounts made so far are recorded for teardown. The owner record
// is written first, so any bundle left on disk can be listed and adopted.
func (c *Container) provision() error {
	dir, err := os.MkdirTemp(c.b.cfg.TempDir, c.b.cfg.Prefix+c.id+"-")
	if err != nil {
		return fmt.Errorf("bundle dir: %w", err)
	}
	c.dir = dir
	c.stateDir = filepath.Join(dir, "state")
	rootfs := filepath.Join(dir, "rootfs")
	c.mountTmpfs()
	if err := c.writeOwner(); err != nil {
		return err
	}
	bs := c.bundleSpec(rootfs)
	if c.spec.RootFS.Dir != "" {
		err = c.mountOverlay(c.spec.RootFS.Dir, rootfs)
	} else {
		err = makeDirs(rootfs, rootDirs(bs))
	}
	if err != nil {
		return err
	}
	return writeConfig(dir, BuildOCISpec(bs))
}

// bundleSpec maps the sandbox spec onto the bundle.
func (c *Container) bundleSpec(rootfs string) BundleSpec {
	s := c.spec
	bs := BundleSpec{
		Hostname:     c.b.cfg.Hostname,
		CgroupsPath:  strings.TrimSuffix(c.b.cfg.CgroupParent, "/") + "/" + c.id,
		RootfsPath:   rootfs,
		ReadonlyRoot: s.RootFS.ReadOnly,
		Args:         s.Init,
		Env:          s.Env,
		Limits:       s.Limits,
		Network:      s.EffectiveNetwork(),
		UIDMap:       s.UIDMap,
		GIDMap:       s.GIDMap,
		Mounts:       s.Mounts,
		Seccomp:      c.b.filter,
	}
	if len(bs.Args) == 0 {
		bs.Args = KeepaliveArgs
	}
	if s.RootFS.Dir == "" {
		bs.HostBinds = c.b.cfg.HostBinds
	}
	return bs
}

// rootDirs are the mount points an empty root needs.
func rootDirs(bs BundleSpec) []string {
	dirs := append([]string{}, pseudoDirs...)
	for _, hb := range bs.HostBinds {
		dirs = append(dirs, strings.TrimPrefix(hb, "/"))
	}
	for _, m := range bs.Mounts {
		dirs = append(dirs, strings.TrimPrefix(m.Target, "/"))
	}
	return dirs
}

func makeDirs(root string, dirs []string) error {
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			return fmt.Errorf("rootfs mkdir %s: %w", d, err)
		}
	}
	return nil
}

// mountTmpfs mounts a private tmpfs over the bundle so the runtime can make
// the root mount private even when the temp directory has shared or locked
// propagation (nested containers). Non-fatal: a plain directory works where
// the temp directory already is a private tmpfs.
func (c *Container) mountTmpfs() {
	if err := mount("tmpfs", c.dir, "tmpfs", 0, ""); err != nil {
		c.b.cfg.Logger.Warn("runc: bundle tmpfs mount failed (non-fatal)", "err", err)
		return
	}
	c.mounts = append(c.mounts, c.dir)
	if err := mount("", c.dir, "", syscall.MS_PRIVATE, ""); err != nil {
		c.b.cfg.Logger.Warn("runc: bundle make-private failed (non-fatal)", "err", err)
	}
}

// mountOverlay lays a per-sandbox writable layer (upper, on the bundle's
// tmpfs) over the read-only image (lower) at merged. Writes stay in the
// sandbox, vanish on Remove and never change the image.
func (c *Container) mountOverlay(lower, merged string) error {
	upper := filepath.Join(c.dir, "upper")
	work := filepath.Join(c.dir, "work")
	if err := makeDirs("/", []string{upper, work, merged}); err != nil {
		return err
	}
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", lower, upper, work)
	if err := mount("overlay", merged, "overlay", 0, opts); err != nil {
		return fmt.Errorf("overlay mount: %w", err)
	}
	c.mounts = append(c.mounts, merged)
	return nil
}

func writeConfig(bundle string, spec OCISpec) error {
	data, err := json.MarshalIndent(spec, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal config.json: %w", err)
	}
	return os.WriteFile(filepath.Join(bundle, "config.json"), data, 0o600)
}
