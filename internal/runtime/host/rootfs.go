package host

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// rootfs returns the unpacked, read-only root filesystem of img (once per
// image id: runners of the same image share it as their lower layer).
func (b *Backend) rootfs(ctx context.Context, im Images, img string) (string, imageMeta, error) {
	info, err := im.InspectImage(ctx, img)
	if err != nil {
		return "", imageMeta{}, err
	}
	meta := imageMeta{Env: info.Env, Entrypoint: info.Entrypoint}
	if len(meta.Entrypoint) == 0 {
		return "", meta, fmt.Errorf("runner image %s has no entrypoint", img)
	}
	id := strings.TrimPrefix(info.ID, "sha256:")
	if id == "" || strings.ContainsAny(id, "/.") {
		return "", meta, fmt.Errorf("runner image %s: bad id %q", img, info.ID)
	}
	dir := filepath.Join(Dir, "rootfs", id)
	b.mu.Lock()
	defer b.mu.Unlock() // one unpack at a time; later runners find it done
	if _, err := os.Stat(filepath.Join(dir, ".complete")); err == nil {
		return dir, meta, nil
	}
	if err := unpack(ctx, im, img, dir); err != nil {
		return "", meta, err
	}
	pruneRootfs(dir, keepRootfs)
	return dir, meta, nil
}

// unpack exports img into dir (via dir.tmp, renamed when complete).
func unpack(ctx context.Context, im Images, img, dir string) error {
	tmp := dir + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	for _, d := range []string{Dir, filepath.Dir(dir)} {
		if err := os.MkdirAll(d, 0o711); err != nil {
			return err
		}
		_ = os.Chmod(d, 0o711)
	}
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(im.ExportImage(ctx, img, pw)) }()
	if err := untar(pr, tmp); err != nil {
		pr.CloseWithError(err)
		_ = os.RemoveAll(tmp)
		return fmt.Errorf("unpack %s: %w", img, err)
	}
	if err := os.WriteFile(filepath.Join(tmp, ".complete"), nil, 0o644); err != nil {
		return err
	}
	_ = os.RemoveAll(dir)
	return os.Rename(tmp, dir)
}

// keepRootfs: unpacked images kept besides those in use (runners of
// several profiles' images don't re-unpack each other's).
const keepRootfs = 3

// pruneRootfs deletes unpacked images no runner uses (runners/*/lower),
// keeping the keep most recent and current.
func pruneRootfs(current string, keep int) {
	root := filepath.Dir(current)
	inUse := map[string]bool{current: true}
	if rs, err := os.ReadDir(filepath.Join(Dir, "runners")); err == nil {
		for _, r := range rs {
			if b, err := os.ReadFile(filepath.Join(Dir, "runners", r.Name(), "lower")); err == nil {
				inUse[strings.TrimSpace(string(b))] = true
			}
		}
	}
	es, err := os.ReadDir(root)
	if err != nil {
		return
	}
	type cand struct {
		path string
		mod  int64
	}
	var cs []cand
	for _, e := range es {
		p := filepath.Join(root, e.Name())
		if !e.IsDir() || inUse[p] || strings.HasSuffix(p, ".tmp") {
			continue
		}
		if st, err := os.Stat(filepath.Join(p, ".complete")); err == nil {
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

// imageMeta is what starting a runner needs from its image.
type imageMeta struct {
	Env        []string
	Entrypoint []string
}

// untar extracts a docker export (regular files, dirs, symlinks, hard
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
	mode := os.FileMode(h.Mode) & os.ModePerm
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil { // parents may come later
		return err
	}
	switch h.Typeflag {
	case tar.TypeDir:
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	case tar.TypeReg:
		f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, tr); err != nil {
			f.Close()
			return err
		}
		if err := f.Close(); err != nil {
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
		return nil // devices, fifos: not in runner images (docker export has none)
	}
	if err := lchown(nil, p, h); err != nil {
		return err
	}
	// chmod after chown: chown clears setuid/setgid (sudo needs them)
	return os.Chmod(p, mode|os.FileMode(setBits(h.Mode)))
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

func lchown(prev error, p string, h *tar.Header) error {
	if prev != nil {
		return prev
	}
	if os.Geteuid() != 0 {
		return nil // tests: unprivileged
	}
	return os.Lchown(p, h.Uid, h.Gid)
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
