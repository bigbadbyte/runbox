package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// checkoutInputs are actions/checkout's inputs the native runner knows.
var checkoutInputs = []string{"repository", "ref", "token", "ssh-key", "ssh-known-hosts", "ssh-strict", "ssh-user",
	"persist-credentials", "path", "clean", "filter", "sparse-checkout", "sparse-checkout-cone-mode", "fetch-depth",
	"fetch-tags", "show-progress", "lfs", "submodules", "set-safe-directory", "github-server-url", "allow-unsafe-pr-checkout"}

func init() {
	registerNative("actions/checkout", native{inputs: checkoutInputs, accepts: checkoutAccepts, run: runCheckout})
}

// checkoutAccepts: the native checkout does what the step asks. SSH keys,
// sparse or filtered clones, LFS, submodules and the events where the
// real action guards against fork code keep the real action.
func checkoutAccepts(r *stepRun, with map[string]string) bool {
	for _, k := range []string{"ssh-key", "filter", "sparse-checkout"} {
		if v, _ := lookupFold(with, k); v != "" {
			return false
		}
	}
	for _, k := range []string{"lfs", "submodules"} {
		if v, _ := lookupFold(with, k); v != "" && !strings.EqualFold(v, "false") {
			return false
		}
	}
	ev := r.github("event_name")
	return ev != "pull_request_target" && ev != "workflow_run"
}

// checkout is one native actions/checkout.
type checkout struct {
	r      *stepRun
	with   map[string]string
	dir    string // the clone, under the workspace
	url    string
	server string
	token  string
	ref    string // the full ref checked out, or the commit asked for
}

var shaRE = regexp.MustCompile(`^[0-9a-fA-F]{40}([0-9a-fA-F]{24})?$`)

// runCheckout clones or fetches repository@ref into path with git (no
// Node needed). With no repository (a local run outside GitHub) the
// workspace is used as it is.
func runCheckout(ctx context.Context, r *stepRun, with map[string]string) (int, error) {
	c, err := newCheckout(r, with)
	if err != nil || c == nil {
		return 0, err
	}
	r.log("stdout", fmt.Sprintf("runbox: actions/checkout runs natively: git fetch of %s into %s", c.url, c.dir))
	steps := []func(context.Context) error{c.init, c.clean, c.fetch, c.persist, c.outputs}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return 1, err
		}
	}
	return 0, nil
}

func newCheckout(r *stepRun, with map[string]string) (*checkout, error) {
	c := &checkout{r: r, with: with}
	repo := c.input("repository", r.github("repository"))
	if repo == "" {
		r.log("stdout", "runbox: no repository (github.repository is unset): the workspace is used as it is")
		return nil, nil
	}
	ws := r.j.cfg.Workdir
	c.dir = path.Join(ws, c.input("path", ""))
	if c.dir != ws && !strings.HasPrefix(c.dir, strings.TrimSuffix(ws, "/")+"/") {
		return nil, fmt.Errorf("path %q is outside the workspace", c.input("path", ""))
	}
	c.server = strings.TrimSuffix(c.input("github-server-url", r.github("server_url")), "/")
	if c.server == "" {
		c.server = "https://github.com"
	}
	c.url = c.server + "/" + repo
	if c.token = c.input("token", r.github("token")); c.token != "" {
		r.masker.Add(c.token)
		r.masker.Add(c.auth())
	}
	return c, nil
}

// input is with.<k> (any case), else def.
func (c *checkout) input(k, def string) string {
	if v, ok := lookupFold(c.with, k); ok && v != "" {
		return v
	}
	return def
}

func (c *checkout) flag(k string, def bool) bool {
	b, err := strconv.ParseBool(c.input(k, strconv.FormatBool(def)))
	return err == nil && b || err != nil && def
}

// auth is the HTTP header value for the token (as actions/checkout's).
func (c *checkout) auth() string {
	return "AUTHORIZATION: basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+c.token))
}

// git runs git in the clone; the token goes in the environment only.
func (c *checkout) git(ctx context.Context, args ...string) error {
	c.r.extra = map[string]string{"GIT_TERMINAL_PROMPT": "0"}
	if c.token != "" {
		c.r.extra["GIT_CONFIG_COUNT"], c.r.extra["GIT_CONFIG_KEY_0"] = "1", "http."+c.server+"/.extraheader"
		c.r.extra["GIT_CONFIG_VALUE_0"] = c.auth()
	}
	code, err := c.r.exec(ctx, Proc{Args: append([]string{"git"}, args...), Dir: c.dir})
	if err = hint(err, "the native actions/checkout needs git on the box's PATH"); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("git %s exited with code %d", gitCommand(args), code)
	}
	return nil
}

// gitCommand is git's subcommand among args (after any -c name=value).
func gitCommand(args []string) string {
	for len(args) > 2 && args[0] == "-c" {
		args = args[2:]
	}
	return args[0]
}

// gitOut is git's output (its first line), not logged.
func (c *checkout) gitOut(ctx context.Context, args ...string) (string, error) {
	var out bytes.Buffer
	p := Proc{Args: append([]string{"git"}, args...), Dir: c.dir, Env: envList(c.r.procEnv()), Stdout: &out,
		Stderr: &lineWriter{fn: func(l string) { c.r.log("stderr", l) }}}
	proc, err := c.r.j.cfg.Host.Start(ctx, p)
	if err != nil {
		return "", hint(&startError{"git", err}, "the native actions/checkout needs git on the box's PATH")
	}
	code, err := proc.Wait()
	p.Stderr.(*lineWriter).Flush()
	if err == nil && code != 0 {
		err = fmt.Errorf("git %s exited with code %d", args[0], code)
	}
	line, _, _ := strings.Cut(out.String(), "\n")
	return strings.TrimSpace(line), err
}

func (c *checkout) init(ctx context.Context) error {
	if err := c.r.j.cfg.Host.MkdirAll(c.dir); err != nil {
		return err
	}
	if _, err := c.r.j.cfg.Host.ReadFile(path.Join(c.dir, ".git", "HEAD")); err == nil {
		return c.git(ctx, "remote", "set-url", "origin", c.url)
	}
	if err := c.git(ctx, "init", "-q", c.dir); err != nil {
		return err
	}
	return c.git(ctx, "remote", "add", "origin", c.url)
}

// clean resets an existing clone (clean: true, the default).
func (c *checkout) clean(ctx context.Context) error {
	if !c.flag("clean", true) {
		return nil
	}
	if _, err := c.gitOut(ctx, "rev-parse", "--verify", "-q", "HEAD"); err != nil {
		return nil // a new clone: nothing to clean
	}
	if err := c.git(ctx, "clean", "-ffdx"); err != nil {
		return err
	}
	return c.git(ctx, "reset", "--hard", "HEAD")
}

// fetch fetches the ref (or commit) and checks it out: a branch as a local
// branch, a tag or other ref detached, as actions/checkout does.
func (c *checkout) fetch(ctx context.Context) error {
	ref, sha, err := c.target(ctx)
	if err != nil {
		return err
	}
	c.ref = ref
	if ref == "" {
		c.ref = sha
	}
	args, err := c.fetchArgs()
	if err != nil {
		return err
	}
	local := localRef(ref)
	switch {
	case sha != "" && ref != "":
		args = append(args, "+"+sha+":"+local)
	case sha != "":
		args = append(args, sha)
	default:
		args = append(args, "+"+ref+":"+local)
	}
	if err := c.git(ctx, args...); err != nil {
		return err
	}
	if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return c.git(ctx, "checkout", "-q", "--force", "-B", b, local)
	}
	if ref == "" {
		return c.git(ctx, "checkout", "-q", "--force", sha)
	}
	return c.git(ctx, "checkout", "-q", "--force", local)
}

// fetchArgs are git fetch's options and remote, by fetch-depth (0: all
// branches and tags) and fetch-tags.
func (c *checkout) fetchArgs() ([]string, error) {
	args := []string{"-c", "protocol.version=2", "fetch", "--prune", "--no-recurse-submodules"}
	depth, err := strconv.Atoi(c.input("fetch-depth", "1"))
	if err != nil || depth < 0 {
		return nil, fmt.Errorf("fetch-depth %q is not a number ≥ 0", c.input("fetch-depth", ""))
	}
	if depth == 0 {
		return append(args, "origin", "+refs/heads/*:refs/remotes/origin/*", "+refs/tags/*:refs/tags/*"), nil
	}
	args = append(args, "--depth="+strconv.Itoa(depth))
	if !c.flag("fetch-tags", false) {
		args = append(args, "--no-tags")
	}
	return append(args, "origin"), nil
}

// target is the full ref and commit to check out: with.ref, else the
// event's (the workflow's own repository), else the default branch.
func (c *checkout) target(ctx context.Context) (string, string, error) {
	ref, sha := c.input("ref", ""), ""
	if ref == "" && strings.EqualFold(c.input("repository", c.r.github("repository")), c.r.github("repository")) {
		ref, sha = c.r.github("ref"), c.r.github("sha")
	}
	if shaRE.MatchString(ref) {
		return "", ref, nil
	}
	if ref == "" && sha != "" {
		return "", sha, nil
	}
	if strings.HasPrefix(ref, "refs/") {
		return ref, sha, nil
	}
	args := []string{"ls-remote", "origin", "refs/heads/" + ref, "refs/tags/" + ref}
	if ref == "" {
		args = []string{"ls-remote", "--symref", "origin", "HEAD"}
	}
	line, err := c.gitOut(ctx, args...)
	if err != nil {
		return "", "", err
	}
	// "<sha> <ref>", or "ref: <ref> HEAD" for --symref
	if f := strings.Fields(line); len(f) >= 2 && strings.HasPrefix(f[1], "refs/") {
		return f[1], sha, nil
	}
	return "", "", fmt.Errorf("%s has no branch or tag %q", c.url, ref)
}

// localRef is where a fetched ref is kept.
func localRef(ref string) string {
	if b, ok := strings.CutPrefix(ref, "refs/heads/"); ok {
		return "refs/remotes/origin/" + b
	}
	if strings.HasPrefix(ref, "refs/tags/") {
		return ref
	}
	return "refs/remotes/" + strings.TrimPrefix(ref, "refs/")
}

// persist keeps the token in the clone's git config for later steps
// (persist-credentials, the default), removed by a post hook.
func (c *checkout) persist(ctx context.Context) error {
	if c.token == "" || !c.flag("persist-credentials", true) {
		return nil
	}
	key := "http." + c.server + "/.extraheader"
	if err := c.git(ctx, "config", "--local", key, c.auth()); err != nil {
		return err
	}
	r := c.r
	r.j.posts = append(r.j.posts, hook{phase: PhasePost, index: r.topIndex(), step: r.step, env: merged(r.f.env, r.env),
		run: func(ctx context.Context, pr *stepRun, _ *action) (int, error) {
			pc := &checkout{r: pr, dir: c.dir}
			if err := pc.git(ctx, "config", "--local", "--unset-all", key); err != nil {
				return 1, err
			}
			return 0, nil
		}})
	return nil
}

// outputs sets ref and commit.
func (c *checkout) outputs(ctx context.Context) error {
	commit, err := c.gitOut(ctx, "rev-parse", "HEAD")
	if err != nil {
		return err
	}
	c.r.setOutput("ref", c.ref)
	c.r.setOutput("commit", commit)
	return nil
}
