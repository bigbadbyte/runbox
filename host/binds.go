package host

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Bind is one read-only rootfs bind: host directory Src appears at jail
// path Dst.
type Bind struct {
	Dst string // jail path, one of AllowedBindDsts, e.g. "/usr"
	Src string // host directory
}

// allowedBindDsts are the jail paths a bind may target: the jail's system
// directories. Anything else (/, /proc, /dev, /tmp, ...) is refused.
var allowedBindDsts = map[string]bool{"/bin": true, "/usr": true, "/lib": true, "/lib64": true, "/etc": true}

// stat is os.Stat; a variable so tests can simulate hosts without /lib64.
var stat = os.Stat

// DefaultBinds are the host system directories (/lib64 only if present).
func DefaultBinds() []Bind {
	out := []Bind{{"/bin", "/bin"}, {"/usr", "/usr"}, {"/lib", "/lib"}, {"/etc", "/etc"}}
	if _, err := stat("/lib64"); err == nil {
		out = append(out, Bind{"/lib64", "/lib64"})
	}
	return out
}

// checkBind is the pure part of bind validation, applied to every bind the
// backend is configured with.
func checkBind(b Bind) error {
	if !allowedBindDsts[b.Dst] {
		return fmt.Errorf("bind destination %q not allowed (one of /bin /usr /lib /lib64 /etc)", b.Dst)
	}
	if b.Src == "" || !filepath.IsAbs(b.Src) || filepath.Clean(b.Src) != b.Src || b.Src == "/" {
		return fmt.Errorf("bind %s: source %q must be an absolute, clean path other than /", b.Dst, b.Src)
	}
	return nil
}

// ResolveBinds validates a configured jail path → host directory map. Every
// source must be an absolute, clean path to an existing directory (symlinks
// are resolved, so the checked path is the one mounted), must not be "/",
// and must not contain tempDir, where jails are built (binding a tree that
// holds the jail into the jail would let teardown walk into itself). An
// empty map yields DefaultBinds. Any invalid entry is an error: the caller
// must refuse to run (fail closed).
func ResolveBinds(cfg map[string]string, tempDir string) ([]Bind, error) {
	if len(cfg) == 0 {
		return DefaultBinds(), nil
	}
	tmp := filepath.Clean(tempDir)
	out := make([]Bind, 0, len(cfg))
	for dst, src := range cfg {
		b, err := resolveBind(dst, src, tmp)
		if err != nil {
			return nil, err
		}
		out = append(out, b)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Dst < out[j].Dst })
	return out, nil
}

func resolveBind(dst, src, tmp string) (Bind, error) {
	d := filepath.Clean("/" + strings.TrimSpace(dst))
	s := strings.TrimSpace(src)
	if err := checkBind(Bind{Dst: d, Src: s}); err != nil {
		return Bind{}, err
	}
	real, err := filepath.EvalSymlinks(s)
	if err != nil {
		return Bind{}, fmt.Errorf("bind %s: source %q: %w", d, src, err)
	}
	if info, err := os.Stat(real); err != nil || !info.IsDir() {
		return Bind{}, fmt.Errorf("bind %s: source %q is not a directory", d, src)
	}
	if real == "/" {
		return Bind{}, fmt.Errorf("bind %s: source must not be /", d)
	}
	if real == tmp || strings.HasPrefix(tmp+"/", real+"/") {
		return Bind{}, fmt.Errorf("bind %s: source %q contains the sandbox temp base %s", d, src, tmp)
	}
	return Bind{Dst: d, Src: real}, nil
}
