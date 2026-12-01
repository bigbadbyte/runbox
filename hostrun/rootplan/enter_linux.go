//go:build linux

package rootplan

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// droppedCaps leave the bounding set before the entrypoint: no kernel
// modules, raw I/O ports or reboot (dockerd and bwrap need none of them).
// CAP_MKNOD stays: the nested runc creates /dev nodes; the unit's device
// policy keeps any block device unusable.
var droppedCaps = []uintptr{capSysModule, capSysRawio, capSysBoot}

// Capability numbers (linux/capability.h); syscall has no names for them.
const (
	capSysModule = 16
	capSysRawio  = 17
	capSysBoot   = 22
)

// kernel is the system calls Enter makes; tests replace it (none of them
// can run unprivileged).
var kernel = struct {
	mount       func(source, target, fstype string, flags uintptr, data string) error
	unmount     func(target string, flags int) error
	statfs      func(path string, st *syscall.Statfs_t) error
	chdir       func(path string) error
	pivotRoot   func(newroot, putold string) error
	sethostname func(name []byte) error
	capDrop     func(c uintptr) error
	exec        func(argv0 string, argv, env []string) error
}{
	mount: syscall.Mount, unmount: syscall.Unmount, statfs: syscall.Statfs, chdir: syscall.Chdir,
	pivotRoot: syscall.PivotRoot, sethostname: syscall.Sethostname, capDrop: capDrop, exec: syscall.Exec,
}

// capDrop removes c from the bounding set; a capability the kernel doesn't
// know (EINVAL) is already absent.
func capDrop(c uintptr) error {
	if _, _, e := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_CAPBSET_DROP, c, 0); e != 0 && e != syscall.EINVAL {
		return e
	}
	return nil
}

// Enter builds the root from s, pivots into it, drops capabilities and
// execs the entrypoint. Call it in a fresh mount, pid, uts, ipc and cgroup
// namespace (the helper process); it returns only on error.
func Enter(s Spec) error {
	steps, err := Plan(s)
	if err != nil {
		return err
	}
	skip := false
	for _, st := range steps {
		if st.Kind == Optional {
			_, err := os.Stat(st.Source)
			skip = err != nil
			continue
		}
		if skip {
			skip = false
			continue
		}
		if err := run(st); err != nil {
			return err
		}
	}
	if s.Hostname != "" {
		if err := kernel.sethostname([]byte(s.Hostname)); err != nil {
			return fmt.Errorf("sethostname: %w", err)
		}
	}
	for _, c := range droppedCaps {
		if err := kernel.capDrop(c); err != nil {
			return fmt.Errorf("drop capability %d: %w", c, err)
		}
	}
	argv0, err := lookPath(s.Argv[0], s.Env)
	if err != nil {
		return err
	}
	return kernel.exec(argv0, s.Argv, s.Env)
}

func run(st Step) error {
	var err error
	switch st.Kind {
	case Mount:
		err = kernel.mount(st.Source, st.Target, st.FSType, st.Flags, st.Data)
	case Remount:
		err = remountRO(st.Target)
	case Propagate:
		err = kernel.mount("", st.Target, "", st.Flags, "")
	case Mkdir:
		err = os.MkdirAll(st.Target, 0o755)
	case Touch:
		err = touch(st.Target)
	case Symlink:
		err = os.Symlink(st.Source, st.Target)
		if errors.Is(err, os.ErrExist) {
			err = nil
		}
	case Pivot:
		err = pivot(st.Target)
	}
	if err != nil {
		return fmt.Errorf("sandbox step %d %s %s: %w", st.Kind, st.Source, st.Target, err)
	}
	return nil
}

// remountRO makes a bind read-only, keeping the locked flags it already has
// (a bind remount must repeat nosuid/nodev/noexec or the kernel refuses).
func remountRO(target string) error {
	var st syscall.Statfs_t
	if err := kernel.statfs(target, &st); err != nil {
		return err
	}
	keep := uintptr(st.Flags) & (syscall.MS_NOSUID | syscall.MS_NODEV | syscall.MS_NOEXEC)
	return kernel.mount("", target, "", syscall.MS_BIND|syscall.MS_REMOUNT|syscall.MS_RDONLY|keep, "")
}

func touch(p string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}

// pivot makes root the new / and removes every path to the old one.
func pivot(root string) error {
	// pivot_root needs root to be a mount point (the overlay is).
	if err := kernel.chdir(root); err != nil {
		return err
	}
	if err := kernel.pivotRoot(".", "."); err != nil {
		return fmt.Errorf("pivot_root: %w", err)
	}
	// the old root is now stacked under "/": detach it
	if err := kernel.unmount(".", syscall.MNT_DETACH); err != nil {
		return fmt.Errorf("detach old root: %w", err)
	}
	return kernel.chdir("/")
}

// lookPath resolves argv0 with the entrypoint's PATH (after the pivot).
func lookPath(argv0 string, env []string) (string, error) {
	if filepath.IsAbs(argv0) {
		return argv0, nil
	}
	path := "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	for _, e := range env {
		if len(e) > 5 && e[:5] == "PATH=" {
			path = e[5:]
		}
	}
	for _, d := range filepath.SplitList(path) {
		p := filepath.Join(d, argv0)
		if st, err := os.Stat(p); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	return "", fmt.Errorf("entrypoint %s not found in PATH", argv0)
}
