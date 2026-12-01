package hostrun

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// keepRootfs: unpacked images kept besides those in use (sandboxes of
// several images don't re-unpack each other's).
const keepRootfs = 3

// completeMarker marks a fully unpacked image.
const completeMarker = ".complete"

// unpackFrom extracts an image export from r into dir (via dir.tmp,
// renamed when complete).
func unpackFrom(r io.Reader, dir string) error {
	tmp := dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	if err := untar(r, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, completeMarker), nil, 0o644); err != nil {
		return err
	}
	_ = os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}

// pruneRootfs deletes unpacked images no sandbox uses (runners/*/lower),
// keeping the keep most recent and current.
func pruneRootfs(l layout, current string, keep int) {
	inUse := map[string]bool{current: true}
	if rs, err := os.ReadDir(l.runners()); err == nil {
		for _, r := range rs {
			if b, err := os.ReadFile(filepath.Join(l.runners(), r.Name(), "lower")); err == nil {
				inUse[strings.TrimSpace(string(b))] = true
			}
		}
	}
	es, err := os.ReadDir(filepath.Dir(current))
	if err != nil {
		return
	}
	type cand struct {
		path string
		mod  int64
	}
	var cs []cand
	for _, e := range es {
		p := filepath.Join(filepath.Dir(current), e.Name())
		if !e.IsDir() || inUse[p] || strings.HasSuffix(p, ".tmp") {
			continue
		}
		if st, err := os.Stat(filepath.Join(p, completeMarker)); err == nil {
			cs = append(cs, cand{p, st.ModTime().UnixNano()})
		}
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].mod > cs[j].mod })
	for i, c := range cs {
		if i >= keep-1 { // current counts as one kept
			_ = os.RemoveAll(c.path)
		}
	}
}

// untar extracts an image export (regular files, dirs, symlinks, hard
// links; ownership and modes kept) into dst. Names never leave dst.
func untar(r io.Reader, dst string) error {
	tr := tar.NewReader(r)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		p, err := within(dst, h.Name)
		if err != nil {
			return err
		}
		if err := extract(tr, h, p, dst); err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
	}
}

func extract(tr *tar.Reader, h *tar.Header, p, dst string) error {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { // parents may come later
		return err
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	case tar.TypeReg:
		if err := writeFile(tr, p); err != nil {
			return err
		}
	case tar.TypeSymlink:
		_ = os.Remove(p)
		return lchown(os.Symlink(h.Linkname, p), p, h)
	case tar.TypeLink:
		src, err := within(dst, h.Linkname)
		if err != nil {
			return err
		}
		_ = os.Remove(p)
		return os.Link(src, p)
	default:
		return nil // devices, fifos: not in images (an export has none)
	}
	if err := lchown(nil, p, h); err != nil {
		return err
	}
	// chmod after chown: chown clears setuid/setgid (sudo needs them)
	return os.Chmod(p, os.FileMode(h.Mode)&os.ModePerm|setBits(h.Mode))
}

func writeFile(r io.Reader, p string) error {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// setBits maps tar's setuid/setgid/sticky bits to os.FileMode.
func setBits(m int64) os.FileMode {
	var out os.FileMode
	if m&0o4000 != 0 {
		out |= os.ModeSetuid
	}
	if m&0o2000 != 0 {
		out |= os.ModeSetgid
	}
	if m&0o1000 != 0 {
		out |= os.ModeSticky
	}
	return out
}

// chownFunc changes ownership (root only; unprivileged tests skip it).
var chownFunc = func(p string, uid, gid int) error {
	if os.Geteuid() != 0 {
		return nil
	}
	return os.Lchown(p, uid, gid)
}

func lchown(prev error, p string, h *tar.Header) error {
	if prev != nil {
		return prev
	}
	return chownFunc(p, h.Uid, h.Gid)
}

// within joins name under dst, refusing paths that leave it, also through
// a symlink extracted earlier (a parent directory must not be a symlink).
func within(dst, name string) (string, error) {
	p := filepath.Join(dst, filepath.Clean("/"+name))
	if p != dst && !strings.HasPrefix(p, dst+string(os.PathSeparator)) {
		return "", fmt.Errorf("tar entry %q leaves the root", name)
	}
	for d := filepath.Dir(p); d != dst && len(d) > len(dst); d = filepath.Dir(d) {
		if st, err := os.Lstat(d); err == nil && st.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("tar entry %q goes through the symlink %s", name, strings.TrimPrefix(d, dst))
		}
	}
	return p, nil
}
