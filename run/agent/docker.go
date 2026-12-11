package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"strings"

	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
)

// EnvDocker names the docker CLI for Docker actions ("": docker on PATH).
const EnvDocker = "RUNBOX_DOCKER"

// ContainerWorkspace is where a Docker action sees the workspace.
const ContainerWorkspace = "/github/workspace"

func init() {
	registerUsing(runDocker, "docker")
	registerPre(dockerPre, "docker")
	stepKinds["docker"] = runDockerStep
}

// runDocker runs a Docker action: its image (built from the action's
// Dockerfile, or docker://ref) with runs.args evaluated against its inputs.
// Its post-entrypoint is queued as the node actions' post is.
func runDocker(ctx context.Context, r *stepRun, a *action) (int, error) {
	runs := a.meta.Runs
	if runs.PostEntrypoint != "" && !a.postQueued {
		a.postQueued = true
		r.j.posts = append(r.j.posts, hook{phase: PhasePost, index: r.topIndex(), step: r.step, act: a,
			cond: runs.PostIf, env: merged(r.f.env, r.env), run: dockerEntry(runs.PostEntrypoint)})
	}
	env := r.childFrame(a).exprEnv(r.env, r.f.status)
	args := make([]string, 0, len(runs.Args))
	for i, s := range runs.Args {
		v, err := eval.String(s, env)
		if err != nil {
			return 0, fmt.Errorf("runs.args[%d]: %w", i, err)
		}
		args = append(args, v)
	}
	return r.runContainer(ctx, a, runs.Entrypoint, args)
}

// dockerPre is a Docker action's pre-entrypoint, if it has one.
func dockerPre(a *action) (usingRunner, *spec.String, bool) {
	if a.meta.Runs.PreEntrypoint == "" {
		return nil, nil, false
	}
	return dockerEntry(a.meta.Runs.PreEntrypoint), a.meta.Runs.PreIf, true
}

func dockerEntry(entrypoint string) usingRunner {
	return func(ctx context.Context, r *stepRun, a *action) (int, error) {
		return r.runContainer(ctx, a, entrypoint, nil)
	}
}

// runDockerStep runs `uses: docker://image` with with.args (split as a
// shell would, without expansion) and with.entrypoint.
func runDockerStep(ctx context.Context, r *stepRun) (int, error) {
	with, err := eval.Map(r.step.With, r.exprEnv())
	if err != nil {
		return 0, fmt.Errorf("with: %w", err)
	}
	args, err := splitArgs(with["args"])
	if err != nil {
		return 0, fmt.Errorf("with.args: %w", err)
	}
	a := &action{dir: r.j.cfg.Workdir, state: map[string]string{}, meta: &spec.Action{Runs: spec.ActionRuns{Using: "docker", Image: r.step.Uses.Value}}}
	return r.runContainer(ctx, a, with["entrypoint"], args)
}

// runContainer runs a's image once: the workspace at ContainerWorkspace,
// the file command files and the event file at their own paths, the
// step's environment passed by name (values never on the command line).
func (r *stepRun) runContainer(ctx context.Context, a *action, entrypoint string, args []string) (int, error) {
	env, err := r.actionEnv(a)
	if err != nil {
		return 0, err
	}
	r.act, r.extra = a, env
	image, err := r.dockerImage(ctx, a)
	if err != nil {
		return 0, err
	}
	if err := r.openFiles(); err != nil {
		return 0, err
	}
	defer r.closeFiles()
	argv := r.dockerRun(image, entrypoint, args)
	code, err := r.exec(ctx, Proc{Args: argv, Dir: r.j.cfg.Workdir})
	err = hint(err, "Docker actions need docker: set "+EnvDocker+" or put docker on the box's PATH")
	if ferr := r.applyFiles(); ferr != nil && err == nil {
		err = ferr
	}
	return code, err
}

// actionEnv is the action's own variables plus its runs.env (evaluated
// against its inputs).
func (r *stepRun) actionEnv(a *action) (map[string]string, error) {
	env := nodeEnv(a)
	vals, err := eval.Map(a.meta.Runs.Env, r.childFrame(a).exprEnv(r.env, r.f.status))
	if err != nil {
		return nil, fmt.Errorf("runs.env: %w", err)
	}
	return merged(vals, env), nil
}

// dockerImage is the image to run: docker://ref as is, else the action's
// Dockerfile built once per job (tagged by the action's directory).
func (r *stepRun) dockerImage(ctx context.Context, a *action) (string, error) {
	img := a.meta.Runs.Image
	if ref, ok := strings.CutPrefix(img, "docker://"); ok {
		return ref, nil
	}
	tag := imageTag(a.dir)
	if r.j.built[tag] {
		return tag, nil
	}
	argv := []string{r.dockerBin(), "build", "-q", "-t", tag, "-f", path.Join(a.dir, img), a.dir}
	code, err := r.exec(ctx, Proc{Args: argv, Dir: a.dir})
	if err = hint(err, "Docker actions need docker: set "+EnvDocker+" or put docker on the box's PATH"); err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("docker build of %s exited with code %d", path.Join(a.dir, img), code)
	}
	r.j.built[tag] = true
	return tag, nil
}

// imageTag names the image built from the action in dir.
func imageTag(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return "runbox-action-" + hex.EncodeToString(sum[:6])
}

func (r *stepRun) dockerBin() string {
	if d := r.j.cfg.BaseEnv[EnvDocker]; d != "" {
		return d
	}
	return "docker"
}

// dockerRun is the docker run command line.
func (r *stepRun) dockerRun(image, entrypoint string, args []string) []string {
	argv := []string{r.dockerBin(), "run", "--rm", "-v", r.j.cfg.Workdir + ":" + ContainerWorkspace, "-w", ContainerWorkspace,
		"-e", "GITHUB_WORKSPACE=" + ContainerWorkspace, "-e", "RUNBOX_WORKSPACE=" + ContainerWorkspace}
	if p := r.j.eventPath; p != "" {
		argv = append(argv, "-v", p+":"+p+":ro")
	}
	mounted := map[string]bool{}
	for _, k := range sortedKeys(r.files) {
		if p := r.files[k]; !mounted[p] {
			mounted[p] = true
			argv = append(argv, "-v", p+":"+p)
		}
	}
	names := merged(r.f.githubEnv(), r.j.env, r.f.env, r.env, r.extra, r.files)
	names["CI"] = "true"
	for _, k := range sortedKeys(names) {
		if k != "GITHUB_WORKSPACE" && k != "RUNBOX_WORKSPACE" {
			argv = append(argv, "-e", k)
		}
	}
	if entrypoint != "" {
		argv = append(argv, "--entrypoint", entrypoint)
	}
	return append(append(argv, image), args...)
}

// hint adds what to do to an error starting a program.
func hint(err error, what string) error {
	var se *startError
	if errors.As(err, &se) {
		return fmt.Errorf("%w (%s)", err, what)
	}
	return err
}

// splitArgs splits s on blanks; single and double quotes group (no
// escapes or expansion).
func splitArgs(s string) ([]string, error) {
	var sp argSplitter
	for _, c := range s {
		sp.add(c)
	}
	if sp.quote != 0 {
		return nil, fmt.Errorf("unterminated %c", sp.quote)
	}
	sp.end()
	return sp.out, nil
}

// argSplitter is splitArgs' state.
type argSplitter struct {
	out   []string
	cur   strings.Builder
	quote rune
	inArg bool
}

func (sp *argSplitter) add(c rune) {
	switch {
	case sp.quote != 0 && c == sp.quote:
		sp.quote = 0
	case sp.quote != 0:
		sp.cur.WriteRune(c)
	case c == '"' || c == '\'':
		sp.quote, sp.inArg = c, true
	case c == ' ' || c == '\t' || c == '\n':
		sp.end()
	default:
		sp.cur.WriteRune(c)
		sp.inArg = true
	}
}

// end closes the current argument, if any.
func (sp *argSplitter) end() {
	if sp.inArg {
		sp.out, sp.inArg = append(sp.out, sp.cur.String()), false
		sp.cur.Reset()
	}
}
