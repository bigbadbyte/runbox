// Package pack turns a list of paths into one stream and back (caches and
// artifacts, RFC 008), and hashes files (hashFiles). A stream is a gzip'd
// tar whose entries are named by the index of the path they came from
// ("0", "0/sub/file", "1", …), so it unpacks into the same list of paths
// anywhere: a cache saved in one workspace restores into another. Unpack
// writes only below the paths it is given (os.Root: no "..", no symlink
// leaves them).
package pack

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// ErrEmpty: none of the paths exists, so there is nothing to pack.
var ErrEmpty = errors.New("pack: none of the paths exists")

// Pack writes the paths that exist (files or directory trees; a symbolic
// link inside a tree is kept as a link) to w. Paths must be absolute.
func Pack(w io.Writer, paths []string) error {
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	n := 0
	for i, p := range paths {
		if !filepath.IsAbs(p) {
			return fmt.Errorf("pack: %q is not absolute", p)
		}
		real, err := filepath.EvalSymlinks(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("pack: %w", err)
		}
		if err := packTree(tw, real, strconv.Itoa(i)); err != nil {
			return fmt.Errorf("pack: %s: %w", p, err)
		}
		n++
	}
	if n == 0 {
		return ErrEmpty
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

// packTree writes root (a file or a directory) under the entry name top.
func packTree(tw *tar.Writer, root, top string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		name := top
		if rel != "." {
			name = top + "/" + filepath.ToSlash(rel)
		}
		return packEntry(tw, p, name, d)
	})
}

func packEntry(tw *tar.Writer, p, name string, d fs.DirEntry) error {
	info, err := d.Info()
	if err != nil {
		return err
	}
	link := ""
	if info.Mode()&fs.ModeSymlink != 0 {
		if link, err = os.Readlink(p); err != nil {
			return err
		}
	}
	if !info.Mode().IsRegular() && !info.IsDir() && link == "" {
		return nil // sockets, devices, pipes: not kept
	}
	h, err := tar.FileInfoHeader(info, link)
	if err != nil {
		return err
	}
	h.Name, h.Uname, h.Gname, h.Uid, h.Gid = name, "", "", 0, 0
	if err := tw.WriteHeader(h); err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(tw, f)
	return err
}

// Unpack writes a Pack stream into paths (the same list, maybe elsewhere),
// creating parent directories. Existing files are overwritten.
func Unpack(r io.Reader, paths []string) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("unpack: %w", err)
	}
	u := &unpacker{paths: paths, roots: map[string]*os.Root{}}
	defer u.close()
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("unpack: %w", err)
		}
		if err := u.entry(h, tr); err != nil {
			return fmt.Errorf("unpack: %s: %w", h.Name, err)
		}
	}
}

type unpacker struct {
	paths []string
	roots map[string]*os.Root
}

func (u *unpacker) close() {
	for _, r := range u.roots {
		r.Close()
	}
}

// root opens dir (made if missing) as a root, once.
func (u *unpacker) root(dir string) (*os.Root, error) {
	if r, ok := u.roots[dir]; ok {
		return r, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	u.roots[dir] = r
	return r, nil
}

// target is where an entry goes: a root and the name inside it.
func (u *unpacker) target(name string) (*os.Root, string, error) {
	top, rel, _ := strings.Cut(name, "/")
	i, err := strconv.Atoi(top)
	if err != nil || i < 0 || i >= len(u.paths) || !filepath.IsAbs(u.paths[i]) {
		return nil, "", fmt.Errorf("no path for entry %q", name)
	}
	p := filepath.Clean(u.paths[i])
	if rel == "" {
		r, err := u.root(filepath.Dir(p))
		return r, filepath.Base(p), err
	}
	r, err := u.root(p)
	return r, filepath.FromSlash(rel), err
}

func (u *unpacker) entry(h *tar.Header, body io.Reader) error {
	r, name, err := u.target(h.Name)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(name); dir != "." {
		if err := r.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	mode := fs.FileMode(h.Mode).Perm()
	switch h.Typeflag {
	case tar.TypeDir:
		return r.MkdirAll(name, mode|0o700)
	case tar.TypeSymlink:
		_ = r.Remove(name)
		return r.Symlink(h.Linkname, name)
	case tar.TypeReg:
		_ = r.Remove(name) // a link in the way is replaced, never followed
		f, err := r.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, body)
		return errors.Join(err, f.Close())
	}
	return nil // other kinds were never packed
}
