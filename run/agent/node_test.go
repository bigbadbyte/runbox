package agent

import (
	"context"
	"strings"
	"testing"
)

const nodeMeta = `inputs:
  my input: {default: d}
runs: {using: node20, main: main.js, pre: pre.js, post: post.js, post-if: "%s"}
`

const nodeJob = `on: push
jobs:
  a:
    runs-on: x
    steps:
      - {id: n, uses: o/n@v1, with: {my input: given}}
      - {uses: o/q@v1}
      - {uses: ./c}
      - run: boom
`

// nodeHost has actions o/n (pre, main, post), o/q (pre skipped by
// pre-if, post on success only) and a composite ./c using o/n@v2.
func nodeHost(log *[]string) *fakeHost {
	h := newHost()
	h.files["/acts/o/n@v1/action.yml"] = strings.Replace(nodeMeta, "%s", "always()", 1)
	h.files["/acts/o/n@v2/action.yml"] = strings.Replace(nodeMeta, "%s", "always()", 1)
	h.files["/acts/o/q@v1/action.yml"] = "runs: {using: node16, main: main.js, pre: pre.js, pre-if: \"false\", post: post.js, post-if: success()}"
	h.files["/w/c/action.yml"] = "runs: {using: composite, steps: [{uses: o/n@v2}]}"
	for _, dir := range []string{"/acts/o/n@v1/", "/acts/o/n@v2/", "/acts/o/q@v1/"} {
		for _, js := range []string{"pre.js", "main.js", "post.js"} {
			h.files[dir+js] = dir + js
			h.scripts[dir+js] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
				*log = append(*log, js[:len(js)-3]+" "+strings.TrimPrefix(dir, "/acts/")+" "+envOf(p, "INPUT_MY_INPUT")+" "+envOf(p, "STATE_k"))
				if js == "main.js" {
					h.appendTo(p, "GITHUB_STATE", "k=v-"+dir[6:10]+"\n")
				}
				return 0, nil
			}
		}
	}
	h.scripts["boom"] = exit(3)
	return h
}

func TestNodeAction(t *testing.T) {
	var log []string
	h := nodeHost(&log)
	res, rec := runWorkflow(t, context.Background(), nodeJob, h, Config{Actions: fakeSource{}, BaseEnv: map[string]string{EnvNode: "/opt/node"}})
	want := []string{
		"pre o/n@v1/ given ", // the composite's o/n@v2 has no pre: only job steps' run
		"main o/n@v1/ given ", "main o/q@v1/  ", "main o/n@v2/ d ",
		"post o/n@v2/ d v-o/n@", "post o/n@v1/ given v-o/n@", // o/q's post: success() only
	}
	if strings.Join(log, "|") != strings.Join(want, "|") {
		t.Fatalf("\n%s\nwant\n%s", strings.Join(log, "\n"), strings.Join(want, "\n"))
	}
	if res.Conclusion != Failure || res.ExitCode != 3 || h.started[0].Args[0] != "/opt/node" {
		t.Fatalf("%+v %v", res, h.started[0].Args)
	}
	checkPhases(t, rec)
}

func checkPhases(t *testing.T, rec *recorder) {
	t.Helper()
	var starts []string
	for _, e := range rec.of(EvStepStart) {
		starts = append(starts, e.Phase+":"+e.Name)
	}
	want := "pre:Pre Run o/n@v1 pre:Pre Run o/q@v1 :Run o/n@v1 :Run o/q@v1 :Run ./c :Run boom post:Post Run o/n@v2 post:Post Run o/q@v1 post:Post Run o/n@v1"
	if strings.Join(starts, " ") != want {
		t.Fatal(strings.Join(starts, " "))
	}
	want = "success/success skipped/skipped success/success success/success success/success failure/failure " +
		"success/success skipped/skipped success/success"
	if ends := rec.ends(); ends != want {
		t.Fatal(ends)
	}
}

func TestNodeMissing(t *testing.T) {
	h := newHost()
	h.files["/acts/o/n@v1/action.yml"] = "runs: {using: node20, main: m.js}"
	h.startErr = errBoom
	res, rec := runWorkflow(t, context.Background(), "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{uses: o/n@v1}]\n", h,
		Config{Actions: fakeSource{}})
	if res.Conclusion != Failure || !strings.Contains(annots(rec), "set RUNBOX_NODE or put node") {
		t.Fatal(annots(rec))
	}
}

func TestHookErrors(t *testing.T) {
	h := newHost()
	h.files["/acts/o/n@v1/action.yml"] = "runs: {using: node20, main: m.js, pre: p.js, pre-if: \"${{ fromJSON('{') }}\"}"
	h.files["/acts/o/w@v1/action.yml"] = "inputs: {a: {default: \"${{ fromJSON('{') }}\"}}\nruns: {using: node20, main: m.js, pre: p.js}"
	h.files["/acts/o/n@v1/m.js"] = "ok"
	h.scripts["ok"] = ok()
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: o/n@v1\n      - uses: o/gone@v1\n" +
		"      - {uses: o/w@v1, env: {E: \"${{ fromJSON('{') }}\"}}\n      - uses: o/w@v1\n      - uses: ./local\n"
	src2 := strings.Replace(src, "o/gone@v1", "o/n@v1", 1)
	for _, s := range []string{src, src2} {
		res, rec := runWorkflow(t, context.Background(), s, h, Config{Actions: fakeSource{}})
		if res.Conclusion != Failure || !strings.Contains(annots(rec), "pre-if:") {
			t.Fatal(annots(rec))
		}
	}
}

func TestHookCancelled(t *testing.T) {
	var log []string
	h := nodeHost(&log)
	ctx, cancel := context.WithCancel(context.Background())
	h.scripts["/acts/o/n@v1/main.js"] = func(context.Context, Proc, *fakeHost) (int, error) { cancel(); return 0, nil }
	res, _ := runWorkflow(t, ctx, nodeJob, h, Config{Actions: fakeSource{}})
	if res.Conclusion != Cancelled || !strings.HasPrefix(log[len(log)-1], "post o/n@v1/") {
		t.Fatal(res, log)
	}
}

func TestStateOutsideAction(t *testing.T) {
	h := newHost()
	h.scripts["st"] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
		h.appendTo(p, "GITHUB_STATE", "a=b\n")
		return 0, nil
	}
	if res, _ := runWorkflow(t, context.Background(), "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: st}]\n", h, Config{}); res.Conclusion != Success {
		t.Fatal(res)
	}
}

func TestGitHubEnv(t *testing.T) {
	h := newHost()
	var got Proc
	var event string
	h.scripts["e"] = func(_ context.Context, p Proc, h *fakeHost) (int, error) {
		got, event = p, h.files[envOf(p, "GITHUB_EVENT_PATH")]
		return 0, nil
	}
	w := mustParse(t, "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: e}]\n")
	rec := &recorder{}
	gh := map[string]any{"repository": "o/r", "run_number": 3.0, "ref_protected": false, "actor": "", "event": map[string]any{"after": "c1"}}
	res := Run(context.Background(), Config{Host: h, Sink: rec, Workdir: "/w"}, Request{Workflow: w, Job: w.Jobs[0], Contexts: map[string]any{"github": gh}})
	if res.Conclusion != Success || envOf(got, "GITHUB_REPOSITORY") != "o/r" || envOf(got, "GITHUB_RUN_NUMBER") != "3" ||
		envOf(got, "GITHUB_REF_PROTECTED") != "false" || strings.Contains(strings.Join(got.Env, " "), "GITHUB_ACTOR=") {
		t.Fatal(res, got.Env)
	}
	if event != `{"after":"c1"}` || len(h.files) != 0 {
		t.Fatal(event, h.files)
	}
	gh["event"] = func() {}
	if res := Run(context.Background(), Config{Host: h, Sink: rec, Workdir: "/w"}, Request{Workflow: w, Job: w.Jobs[0],
		Contexts: map[string]any{"github": gh}}); res.Conclusion != Failure {
		t.Fatal(res)
	}
	h.tempErr = errBoom
	if res, _ := runWorkflow(t, context.Background(), "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{run: e}]\n", h, Config{}); res.Conclusion != Failure {
		t.Fatal(res)
	}
}
