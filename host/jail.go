package host

import (
	"context"
	"crypto/rand"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox"
	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/safefs"
)

// System-call seams; tests replace them so the jail logic is exercised
// without root and without touching real mounts.
var (
	mount      = syscall.Mount
	isReadOnly = safefs.IsReadOnlyMount
)

// devices are the pseudo-devices bound into the jail's /dev.
var devices = []string{"null", "zero", "random", "urandom"}

// CreateDir makes a fresh jail directory <base>/<prefix><yyyymmdd-hhmmss>-<4 hex>.
func CreateDir(base, prefix string) (string, error) {
	ts := time.Now().UTC().Format("20060102-150405")
	var b [2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("random suffix: %w", err)
	}
	dir := filepath.Join(base, fmt.Sprintf("%s%s-%x", prefix, ts, b[:]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("mkdir %s: %w", dir, err)
	}
	return dir, nil
}

// layout creates the mount targets: the skeleton, the bind destinations,
// the spec's mount targets and empty files for the pseudo-devices.
func layout(jail string, binds []Bind, mounts []sandbox.Mount) error {
	dirs := []string{"proc", "tmp", "dev"}
	for _, b := range binds {
		dirs = append(dirs, strings.TrimPrefix(b.Dst, "/"))
	}
	for _, m := range mounts {
		dirs = append(dirs, strings.TrimPrefix(m.Target, "/"))
	}
	for _, d := range dirs {
		if err := os.MkdirAll(filepath.Join(jail, d), 0o755); err != nil {
			return fmt.Errorf("mkdir %s: %w", d, err)
		}
	}
	// Real device nodes are bind-mounted over empty files rather than made
	// with mknod, which the device cgroup blocks inside containers.
	for _, name := range devices {
		f, err := os.OpenFile(filepath.Join(jail, "dev", name), os.O_CREATE|os.O_WRONLY, 0o666)
		if err != nil {
			return fmt.Errorf("create /dev/%s: %w", name, err)
		}
		_ = f.Close()
	}
	return nil
}

// mounter records the mounts it makes so they can be undone.
type mounter struct {
	jail   string
	log    *slog.Logger
	mounts []string
}

// bind bind-mounts src at dst; readOnly makes it read-only and verifies
// that. A bind that should be read-only but is not is fatal: the
// 2026-10-29 incident deleted host /usr/bin through a writable bind.
func (m *mounter) bind(src, dst string, readOnly bool) error {
	if err := mount(src, dst, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind-mount %s: %w", src, err)
	}
	m.mounts = append(m.mounts, dst)
	if !readOnly {
		return nil
	}
	if err := mount("", dst, "", syscall.MS_REMOUNT|syscall.MS_BIND|syscall.MS_RDONLY, ""); err != nil {
		return fmt.Errorf("read-only remount of %s failed, refusing to run: %w", src, err)
	}
	if !isReadOnly(dst) {
		return fmt.Errorf("bind of %s is not read-only, refusing to run", src)
	}
	return nil
}

// setup makes the jail a private mount point and mounts the binds, the
// devices and the spec mounts. On error everything mounted so far is
// recorded in m.mounts for the caller's teardown.
func (m *mounter) setup(binds []Bind, extra []sandbox.Mount) error {
	if err := mount(m.jail, m.jail, "", syscall.MS_BIND, ""); err != nil {
		return fmt.Errorf("bind-mount jail self: %w", err)
	}
	m.mounts = append(m.mounts, m.jail)
	// Private, so the read-only remounts cannot propagate to the parent
	// (a shared /tmp would turn read-only). Non-fatal where unsupported.
	if err := mount("", m.jail, "", syscall.MS_PRIVATE|syscall.MS_REC, ""); err != nil {
		m.log.Warn("jail: make-private failed (non-fatal)", "err", err)
	}
	for _, b := range binds {
		if err := m.bind(b.Src, filepath.Join(m.jail, b.Dst), true); err != nil {
			return err
		}
	}
	for _, name := range devices {
		dst := filepath.Join(m.jail, "dev", name)
		if err := m.bind(filepath.Join("/dev", name), dst, false); err != nil {
			m.log.Warn("jail: device bind failed (non-fatal)", "device", name, "err", err)
		}
	}
	for _, x := range extra {
		if err := m.bind(x.Source, filepath.Join(m.jail, x.Target), x.ReadOnly); err != nil {
			return err
		}
	}
	return nil
}

// writeFiles writes the exec files into the jail, relative to its root. A
// path that would leave the jail is skipped and logged, as are write
// failures (e.g. a path inside a read-only bind): the command still runs,
// which is wisp's behaviour since the jail was introduced.
func writeFiles(log *slog.Logger, jail string, files map[string]string) {
	for name, content := range files {
		dest, ok := jailPath(jail, name)
		if !ok {
			log.Warn("jail: blocked file path traversal", "name", name)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			log.Warn("jail: mkdir for file failed", "name", name, "err", err)
			continue
		}
		if err := os.WriteFile(dest, []byte(content), 0o600); err != nil {
			log.Warn("jail: write file failed", "name", name, "err", err)
		}
	}
}

// jailPath maps a file name to its host path inside jail; false if it
// would lie outside the jail or be the jail itself.
func jailPath(jail, name string) (string, bool) {
	rel := strings.TrimLeft(filepath.Clean(name), "/")
	if rel == "" || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", false
	}
	return filepath.Join(jail, rel), true
}

// entryScript runs inside `unshare --mount --pid --fork`: it pivots into the
// jail, detaches the old root, mounts a /proc that shows only the jail's
// processes and execs the command. The command name is "$1", never
// interpolated into the script.
//
// It fails closed: if the jail cannot be entered, or the host root cannot be
// detached, the command never runs (exit 126). The setup tools are found on
// a fixed PATH, not the caller's, which leaves the command's environment
// untouched.
func entryScript(jail string) string {
	return "#!/bin/sh\n" + entrySetup(jail) + entryLookup
}

// entrySetup enters the jail; any failure ends the script before the command.
func entrySetup(jail string) string {
	q := shellQuote(jail)
	return "sp=/usr/sbin:/usr/bin:/sbin:/bin\n" +
		"fail() { echo \"jail setup failed: $1\" >&2; exit 126; }\n" +
		"PATH=$sp mkdir -p " + q + "/.old_root || fail mkdir\n" +
		"PATH=$sp pivot_root " + q + " " + q + "/.old_root || fail pivot_root\n" +
		"cd / || fail cd\n" +
		"PATH=$sp mount -t proc proc /proc || fail proc\n" +
		"PATH=$sp umount -l /.old_root || fail umount\n"
}

// entryLookup finds the command in the jail's bin directories and execs it.
const entryLookup = "cmd=\"$1\"; shift\n" +
	"for p in /bin/\"$cmd\" /usr/bin/\"$cmd\" /usr/local/bin/\"$cmd\"; do [ -x \"$p\" ] && exec \"$p\" \"$@\"; done\n" +
	"echo \"command not found: $cmd\" >&2; exit 127\n"

func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// checkCommandName refuses names that are not a single path component: the
// jail looks commands up in its bin directories only.
func checkCommandName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return fmt.Errorf("%w: command %q must be a plain name", sandbox.ErrInvalidSpec, name)
	}
	return nil
}

// launch is a jailed run: the jail directory, whether to isolate the
// network, and the argv (Args[0] is the command name).
type launch struct {
	jail   string
	isoNet bool
	args   []string
}

// launcher builds the command for a prepared jail. Tests replace it.
type launcher func(ctx context.Context, l launch) (*exec.Cmd, error)

// unshareLauncher starts the jail with unshare: private mount and PID
// namespaces, plus a loopback-only network namespace when isolated.
func unshareLauncher(ctx context.Context, l launch) (*exec.Cmd, error) {
	if !inJail(l.jail, l.args[0]) {
		return nil, fmt.Errorf("command %q not available in jail", l.args[0])
	}
	entry := filepath.Join(l.jail, "tmp", ".entry")
	if err := os.WriteFile(entry, []byte(entryScript(l.jail)), 0o755); err != nil {
		return nil, fmt.Errorf("write entrypoint: %w", err)
	}
	argv := []string{"--mount", "--pid", "--fork", "--kill-child"}
	if l.isoNet {
		argv = append(argv, "--net")
	}
	argv = append(append(argv, "/bin/sh", entry), l.args...)
	return exec.CommandContext(ctx, "unshare", argv...), nil
}

func inJail(jail, name string) bool {
	for _, dir := range []string{"bin", "usr/bin", "usr/local/bin"} {
		if _, err := os.Stat(filepath.Join(jail, dir, name)); err == nil {
			return true
		}
	}
	return false
}
