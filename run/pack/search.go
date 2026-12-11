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
	"regexp"
	"sort"
	"strings"
)

// Search finds the files of an artifact as actions/upload-artifact does
// (@actions/glob): patterns are absolute; one ending in no glob matches
// that file or every file below that directory; a leading ! excludes;
// hidden files and directories (a name starting with ".") are skipped
// unless hidden. It returns the artifact's root (the one search path, a
// single file's directory, or the common ancestor of several search
// paths) and the files, sorted, relative to it.
func Search(patterns []string, hidden bool) (string, []string, error) {
	var m matcher
	var roots []string
	for _, p := range patterns {
		neg := strings.HasPrefix(p, "!")
		p = filepath.Clean(strings.TrimPrefix(p, "!"))
		if !filepath.IsAbs(p) {
			return "", nil, fmt.Errorf("search: %q is not absolute", p)
		}
		re := regexp.MustCompile(strings.TrimSuffix(globRE(p).String(), "$") + "(?:/.*)?$")
		if neg {
			m.exc = append(m.exc, re)
			continue
		}
		m.inc, roots = append(m.inc, re), append(roots, searchPath(p))
	}
	roots = outermost(roots)
	files := map[string]bool{}
	m.hidden = hidden
	for _, r := range roots {
		if err := m.collect(r, files); err != nil {
			return "", nil, err
		}
	}
	root := artifactRoot(roots, files)
	out := make([]string, 0, len(files))
	for f := range files {
		rel, _ := filepath.Rel(root, f)
		out = append(out, rel)
	}
	sort.Strings(out)
	return root, out, nil
}

// searchPath is the part of p before its first glob segment.
func searchPath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		if strings.ContainsAny(s, "*?[") {
			return filepath.Clean("/" + strings.Join(parts[:i], "/"))
		}
	}
	return p
}

// outermost drops duplicate search paths and those inside another.
func outermost(ps []string) []string {
	sort.Strings(ps)
	var out []string
	for _, p := range ps {
		if n := len(out); n > 0 && (p == out[n-1] || strings.HasPrefix(p, strings.TrimSuffix(out[n-1], "/")+"/")) {
			continue
		}
		out = append(out, p)
	}
	return out
}

// matcher picks a search's files: matching inc and none of exc, hidden
// ones only if hidden.
type matcher struct {
	inc, exc []*regexp.Regexp
	hidden   bool
}

// collect adds the regular files under root (following links to files)
// that m picks.
func (m matcher) collect(root string, files map[string]bool) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && p == root && errors.Is(err, fs.ErrNotExist):
			return filepath.SkipAll
		case err != nil:
			return err
		case p != root && !m.hidden && strings.HasPrefix(d.Name(), "."):
			return skip(d)
		case d.IsDir():
			return nil
		}
		if m.picks(p) {
			files[p] = true
		}
		return nil
	})
}

// picks: p is a regular file (links followed) that m matches.
func (m matcher) picks(p string) bool {
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return false // sockets, broken or directory links
	}
	return anyMatch(m.inc, p) && !anyMatch(m.exc, p)
}

func skip(d fs.DirEntry) error {
	if d.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

// artifactRoot is the artifact's root directory.
func artifactRoot(roots []string, files map[string]bool) string {
	switch {
	case len(roots) == 0:
		return "/"
	case len(roots) > 1:
		return commonDir(roots)
	case len(files) == 1 && files[roots[0]]:
		return filepath.Dir(roots[0])
	}
	return roots[0]
}

// commonDir is the deepest directory holding all of ps.
func commonDir(ps []string) string {
	common := strings.Split(ps[0], "/")
	for _, p := range ps[1:] {
		parts := strings.Split(p, "/")
		n := 0
		for n < len(common) && n < len(parts) && common[n] == parts[n] {
			n++
		}
		common = common[:n]
	}
	return filepath.Clean("/" + strings.Join(common, "/"))
}

// PackFiles writes the files (relative to root) as one stream whose
// entries unpack into a single path: Unpack(r, []string{dest}) puts
// root/x at dest/x.
func PackFiles(w io.Writer, root string, files []string) error {
	if !filepath.IsAbs(root) {
		return fmt.Errorf("pack: %q is not absolute", root)
	}
	if len(files) == 0 {
		return ErrEmpty
	}
	zw := gzip.NewWriter(w)
	tw := tar.NewWriter(zw)
	for _, f := range files {
		rel := filepath.Clean(f)
		if filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, "../") {
			return fmt.Errorf("pack: %q is outside %s", f, root)
		}
		if err := packFile(tw, filepath.Join(root, rel), "0/"+filepath.ToSlash(rel)); err != nil {
			return fmt.Errorf("pack: %s: %w", f, err)
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return zw.Close()
}

// packFile writes one file (links followed) under name.
func packFile(tw *tar.Writer, p, name string) error {
	st, err := os.Stat(p)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	return packEntry(tw, p, name, fs.FileInfoToDirEntry(st))
}
