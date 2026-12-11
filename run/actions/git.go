package actions

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// Git fetches actions with the git command: the version is resolved to a
// commit (git ls-remote), then that commit alone is fetched (depth 1) into
// <Cache>/<owner>/<repo>/<commit>, which later fetches reuse.
type Git struct {
	// Base is the forge's URL; a repository is <Base>/<owner>/<repo>
	// ("": https://github.com).
	Base string
	// Cache keeps fetched commits.
	Cache string
	// Token authenticates (HTTP basic, as GitHub's x-access-token); it is
	// passed in git's environment, never on its command line ("": none).
	Token string
	// Env is git's base environment (nil: this process's).
	Env []string
}

var commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Fetch implements Source.
func (g Git) Fetch(ctx context.Context, r Ref) (Fetched, error) {
	url := strings.TrimRight(g.base(), "/") + "/" + r.Owner + "/" + r.Repo
	commit, err := g.resolve(ctx, url, r.Version)
	if err != nil {
		return Fetched{}, fmt.Errorf("actions: %s: %w", r, err)
	}
	dir := filepath.Join(g.Cache, r.Owner, r.Repo, commit)
	if _, err := os.Stat(dir); err != nil {
		if err := g.clone(ctx, url, commit, dir); err != nil {
			return Fetched{}, fmt.Errorf("actions: %s: %w", r, err)
		}
	}
	return Fetched{Dir: filepath.Join(dir, filepath.FromSlash(r.Path)), Commit: commit}, nil
}

func (g Git) base() string {
	if g.Base == "" {
		return "https://github.com"
	}
	return g.Base
}

// resolve turns a tag or branch into a commit (an annotated tag: the
// commit it points at). A full commit id is taken as is.
func (g Git) resolve(ctx context.Context, url, version string) (string, error) {
	if commitRE.MatchString(version) {
		return version, nil
	}
	out, err := g.git(ctx, "", "ls-remote", "--", url, "refs/tags/"+version, "refs/tags/"+version+"^{}", "refs/heads/"+version)
	if err != nil {
		return "", err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if sha, name, ok := strings.Cut(line, "\t"); ok {
			refs[name] = sha
		}
	}
	for _, name := range []string{"refs/tags/" + version + "^{}", "refs/tags/" + version, "refs/heads/" + version} {
		if sha := refs[name]; sha != "" {
			return sha, nil
		}
	}
	return "", fmt.Errorf("%w: no tag or branch %q", ErrNotFound, version)
}

// clone fetches commit into dir (atomically: a temporary sibling renamed).
func (g Git) clone(ctx context.Context, url, commit, dir string) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".fetch-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck // gone after the rename
	for _, args := range [][]string{
		{"init", "-q"},
		{"fetch", "-q", "--depth", "1", "--", url, commit},
		{"-c", "advice.detachedHead=false", "checkout", "-q", "FETCH_HEAD"},
	} {
		if _, err := g.git(ctx, tmp, args...); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(filepath.Join(tmp, ".git")); err != nil {
		return err
	}
	// MkdirTemp's 0700 would hide the action from a box's other users.
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if err := os.Rename(tmp, dir); err != nil && !exists(dir) {
		return err
	}
	return nil
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// git runs git in dir and returns its stdout.
func (g Git) git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = g.env()
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", args[0], err, strings.TrimSpace(g.mask(errb.String())))
	}
	return out.String(), nil
}

// env is git's environment: no prompts; the token as an extra header.
func (g Git) env() []string {
	env := g.Env
	if env == nil {
		env = os.Environ()
	}
	env = append(env[:len(env):len(env)], "GIT_TERMINAL_PROMPT=0")
	if g.Token != "" {
		auth := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + g.Token))
		env = append(env, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader", "GIT_CONFIG_VALUE_0=Authorization: basic "+auth)
	}
	return env
}

func (g Git) mask(s string) string {
	if g.Token == "" {
		return s
	}
	return strings.ReplaceAll(s, g.Token, "***")
}
