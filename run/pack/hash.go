package pack

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// HashFiles is GitHub's hashFiles(): the regular files under root that
// match one of patterns (relative to root; ** any depth, * and ? within a
// name; a leading ! excludes), sorted, each hashed with SHA-256, then the
// hashes hashed together. No match: "".
func HashFiles(root string, patterns []string) (string, error) {
	var inc, exc []*regexp.Regexp
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		neg := strings.HasPrefix(p, "!")
		re := globRE(strings.TrimPrefix(p, "!"))
		if neg {
			exc = append(exc, re)
		} else {
			inc = append(inc, re)
		}
	}
	files, err := matching(root, inc, exc)
	if err != nil || len(files) == 0 {
		return "", err
	}
	all := sha256.New()
	for _, f := range files {
		sum, err := fileSum(filepath.Join(root, f))
		if err != nil {
			return "", err
		}
		all.Write(sum)
	}
	return hex.EncodeToString(all.Sum(nil)), nil
}

// matching walks root for the files matching inc and none of exc
// (slash-separated, relative to root), sorted.
func matching(root string, inc, exc []*regexp.Regexp) ([]string, error) {
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root && errors.Is(err, fs.ErrNotExist) {
				return filepath.SkipAll
			}
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if anyMatch(inc, rel) && !anyMatch(exc, rel) {
			out = append(out, rel)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

func anyMatch(res []*regexp.Regexp, s string) bool {
	for _, re := range res {
		if re.MatchString(s) {
			return true
		}
	}
	return false
}

func fileSum(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// globRE compiles a glob relative to the root: "**/" any directories,
// "**" anything, "*" anything but '/', "?" one character but '/'. A
// leading "./" is dropped.
func globRE(g string) *regexp.Regexp {
	g = strings.TrimPrefix(g, "./")
	var b strings.Builder
	b.WriteString("^")
	for i := 0; i < len(g); i++ {
		switch {
		case strings.HasPrefix(g[i:], "**/"):
			b.WriteString("(?:.*/)?")
			i += 2
		case strings.HasPrefix(g[i:], "**"):
			b.WriteString(".*")
			i++
		case g[i] == '*':
			b.WriteString("[^/]*")
		case g[i] == '?':
			b.WriteString("[^/]")
		default:
			b.WriteString(regexp.QuoteMeta(g[i : i+1]))
		}
	}
	b.WriteString("$")
	return regexp.MustCompile(b.String())
}
