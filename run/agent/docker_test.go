package agent

import (
	"context"
	"strings"
	"testing"
)

const dockerMeta = `inputs: {who: {default: me}}
runs:
  using: docker
  image: Dockerfile
  args: ["${{ inputs.who }}"]
  env: {E: "e-${{ inputs.who }}"}
  pre-entrypoint: /pre
  post-entrypoint: /post
`

const dockerJob = `on: push
jobs:
  a:
    runs-on: x
    steps:
      - {id: d, uses: o/d@v1, with: {who: you}}
      - {uses: o/d@v1}
      - {uses: "docker://alpine:3", with: {args: "a 'b c'", entrypoint: /bin/x}}
      - run: check ${{ steps.d.outputs.o }}
`

// dockerHost logs each docker command as "<subcommand> <last arg>".
func dockerHost(log *[]string, procs *[]Proc) *fakeHost {
	h := newHost()
	h.files["/acts/o/d@v1/action.yml"] = dockerMeta
	tag := imageTag("/acts/o/d@v1/")
	for _, key := range []string{"/acts/o/d@v1/", tag, "you", "me", "b c"} {
		h.scripts[key] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
			*log, *procs = append(*log, p.Args[1]+" "+strings.Replace(key, tag, "TAG", 1)), append(*procs, p)
			if p.Args[1] == "run" {
				h.appendTo(p, "GITHUB_OUTPUT", "o="+envOf(p, "INPUT_WHO")+"\n")
				h.appendTo(p, "GITHUB_STATE", "s=1\n")
			}
			return 0, nil
		}
	}
	h.scripts["check you"] = ok()
	return h
}

func TestDockerAction(t *testing.T) {
	var log []string
	var procs []Proc
	h := dockerHost(&log, &procs)
	res, rec := runWorkflow(t, context.Background(), dockerJob, h, Config{Actions: fakeSource{}, BaseEnv: map[string]string{EnvDocker: "/d"}})
	if res.Conclusion != Success {
		t.Fatalf("%+v %s", res, annots(rec))
	}
	want := "build /acts/o/d@v1/|run TAG|run TAG|run you|run me|run b c|run TAG|run TAG"
	if got := strings.Join(log, "|"); got != want {
		t.Fatalf("\n%s\nwant\n%s", got, want)
	}
	checkDockerRun(t, procs[3].Args)
	if a := procs[5].Args; strings.Join(a[len(a)-4:], " ") != "/bin/x alpine:3 a b c" {
		t.Fatal(a)
	}
}

func checkDockerRun(t *testing.T, args []string) {
	t.Helper()
	cmd := strings.Join(args, " ")
	for _, want := range []string{"/d run --rm -v /w:/github/workspace -w /github/workspace", "-e GITHUB_WORKSPACE=/github/workspace",
		"-e INPUT_WHO ", "-e E ", "-e GITHUB_OUTPUT ", "-e CI "} {
		if !strings.Contains(cmd, want) {
			t.Errorf("no %q in %s", want, cmd)
		}
	}
	if strings.Contains(cmd, "-e GITHUB_WORKSPACE ") || strings.Contains(cmd, "INPUT_WHO=") {
		t.Fatal(cmd)
	}
}

func TestDockerErrors(t *testing.T) {
	for name, c := range map[string]struct {
		meta, step string
		host       func(h *fakeHost)
		want       string
	}{
		"args":     {meta: `runs: {using: docker, image: docker://x, args: ["${{ fromJSON('{') }}"]}`, want: "runs.args[0]"},
		"env":      {meta: `runs: {using: docker, image: docker://x, env: {A: "${{ fromJSON('{') }}"}}`, want: "runs.env"},
		"build":    {meta: `runs: {using: docker, image: Dockerfile}`, want: "docker build of /acts/o/d@v1/Dockerfile exited with code 4"},
		"start":    {meta: `runs: {using: docker, image: Dockerfile}`, host: func(h *fakeHost) { h.startErr = errBoom }, want: "set RUNBOX_DOCKER"},
		"temp":     {meta: `runs: {using: docker, image: docker://x}`, host: func(h *fakeHost) { h.tempErr = errBoom }, want: "boom"},
		"with":     {step: `{uses: "docker://x", with: {args: "${{ fromJSON('{') }}"}}`, want: "with:"},
		"quote":    {step: `{uses: "docker://x", with: {args: "'a"}}`, want: "unterminated '"},
		"read":     {step: `{uses: "docker://x"}`, host: func(h *fakeHost) { h.readErr = errBoom }, want: "GITHUB_OUTPUT: boom"},
		"run fail": {step: `{uses: "docker://fails"}`, want: "exited with code 2"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHost()
			h.files["/acts/o/d@v1/action.yml"] = c.meta
			h.scripts["/acts/o/d@v1/"] = exit(4)
			h.scripts["x"], h.scripts["fails"] = ok(), exit(2)
			step := c.step
			if step == "" {
				step = "{uses: o/d@v1}"
			}
			if c.host != nil {
				c.host(h)
			}
			res, rec := runWorkflow(t, context.Background(), "on: push\njobs:\n  a:\n    runs-on: x\n    steps: ["+step+"]\n", h,
				Config{Actions: fakeSource{}})
			if res.Conclusion != Failure || !strings.Contains(annots(rec), c.want) {
				t.Fatalf("%+v %s", res, annots(rec))
			}
		})
	}
}

func TestSplitArgs(t *testing.T) {
	for s, want := range map[string]string{"": "", " a  b\t": "a|b", `a "b c" 'd"e' ""`: `a|b c|d"e|`, "x'y z'": "xy z"} {
		got, err := splitArgs(s)
		if err != nil || strings.Join(got, "|") != want {
			t.Errorf("%q: %q %v", s, got, err)
		}
	}
	if _, err := splitArgs(`"a`); err == nil {
		t.Fatal("unterminated accepted")
	}
}
