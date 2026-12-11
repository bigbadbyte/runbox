package agent

import (
	"context"
	"strings"
	"testing"
)

var checkoutGitHub = map[string]any{"repository": "o/r", "ref": "refs/heads/main", "sha": "abc", "token": "tok"}

// fakeGit answers git commands of a native checkout and logs them.
type fakeGit struct {
	log    []string
	remote map[string]string // ls-remote answers by the ref asked
	fail   string            // a subcommand that exits 1
	clone  bool              // the clone exists (rev-parse --verify works)
	absent bool              // no git on the box: starting it fails
}

func (g *fakeGit) script(p Proc) script {
	if p.Args[0] != "git" || g.absent {
		return nil
	}
	return func(_ context.Context, p Proc, _ *fakeHost) (int, error) {
		args := p.Args[1:]
		if args[0] == "-c" {
			args = args[2:]
		}
		g.log = append(g.log, strings.Join(args, " "))
		switch {
		case args[0] == g.fail:
			return 1, nil
		case args[0] == "ls-remote":
			say(p.Stdout, g.remote[args[len(args)-1]])
		case strings.Join(args, " ") == "rev-parse --verify -q HEAD" && !g.clone:
			return 1, nil
		case args[0] == "rev-parse":
			say(p.Stdout, "c0ffee")
		}
		return 0, nil
	}
}

func checkoutHost(g *fakeGit) *fakeHost {
	h := newHost()
	h.dispatch = g.script
	h.scripts["show"] = ok()
	return h
}

func checkoutJob(with string) string {
	return "on: push\njobs:\n  a:\n    runs-on: x\n    outputs: {ref: \"${{ steps.c.outputs.ref }}\", commit: \"${{ steps.c.outputs.commit }}\"}\n" +
		"    steps:\n      - {id: c, uses: actions/checkout@v4, with: " + with + "}\n      - run: show\n"
}

func runCheckoutJob(t *testing.T, h *fakeHost, with string, gh map[string]any, cfg Config) (Result, *recorder) {
	t.Helper()
	w := mustParse(t, checkoutJob(with))
	rec := &recorder{}
	cfg.Host, cfg.Sink, cfg.Workdir = h, rec, "/w"
	return Run(context.Background(), cfg, Request{Workflow: w, Job: w.Jobs[0], Contexts: map[string]any{"github": gh}}), rec
}

func TestNativeCheckout(t *testing.T) {
	gh := map[string]any{"repository": "o/r", "ref": "refs/heads/main", "sha": "abc", "token": "tok-secret-1", "server_url": "https://ghe.x/"}
	for name, c := range map[string]struct {
		with  string
		clone bool
		want  string
		ref   string
	}{
		"event": {with: "{}", want: "init -q /w|remote add origin https://ghe.x/o/r|rev-parse --verify -q HEAD|fetch --prune --no-recurse-submodules --depth=1 " +
			"--no-tags origin +abc:refs/remotes/origin/main|checkout -q --force -B main refs/remotes/origin/main|" +
			"config --local http.https://ghe.x/.extraheader AUTHORIZATION: basic eC1hY2Nlc3MtdG9rZW46dG9rLXNlY3JldC0x|rev-parse HEAD|" +
			"config --local --unset-all http.https://ghe.x/.extraheader", ref: "refs/heads/main"},
		"tag": {with: "{repository: a/b, ref: v4, path: sub, fetch-depth: 0, persist-credentials: false, token: ''}", clone: true,
			want: "remote set-url origin https://ghe.x/a/b|rev-parse --verify -q HEAD|clean -ffdx|reset --hard HEAD|" +
				"ls-remote origin refs/heads/v4 refs/tags/v4|fetch --prune --no-recurse-submodules origin +refs/heads/*:refs/remotes/origin/* " +
				"+refs/tags/*:refs/tags/* +refs/tags/v4:refs/tags/v4|checkout -q --force refs/tags/v4|rev-parse HEAD",
			ref: "refs/tags/v4"},
		"sha": {with: "{ref: 0123456789012345678901234567890123456789, clean: false, persist-credentials: false, fetch-tags: true, fetch-depth: 2}",
			want: "init -q /w|remote add origin https://ghe.x/o/r|fetch --prune --no-recurse-submodules --depth=2 origin " +
				"0123456789012345678901234567890123456789|checkout -q --force 0123456789012345678901234567890123456789|rev-parse HEAD",
			ref: "0123456789012345678901234567890123456789"},
		"default": {with: "{repository: a/b, persist-credentials: false}", want: "init -q /w|remote add origin https://ghe.x/a/b|" +
			"rev-parse --verify -q HEAD|ls-remote --symref origin HEAD|fetch --prune --no-recurse-submodules --depth=1 --no-tags origin " +
			"+refs/heads/dev:refs/remotes/origin/dev|checkout -q --force -B dev refs/remotes/origin/dev|rev-parse HEAD", ref: "refs/heads/dev"},
	} {
		t.Run(name, func(t *testing.T) {
			g := &fakeGit{clone: c.clone, remote: map[string]string{"refs/tags/v4": "s1\trefs/tags/v4", "HEAD": "ref: refs/heads/dev\tHEAD"}}
			h := checkoutHost(g)
			if c.clone {
				h.files["/w/sub/.git/HEAD"] = "ref"
			}
			res, rec := runCheckoutJob(t, h, c.with, gh, Config{})
			got := strings.Join(g.log, "|")
			if res.Conclusion != Success || got != c.want || res.Outputs["ref"] != c.ref || res.Outputs["commit"] != "c0ffee" {
				t.Fatalf("%+v %s\n%s\nwant\n%s", res, annots(rec), got, c.want)
			}
			for _, e := range rec.events {
				if strings.Contains(e.Text, "tok-secret-1") || strings.Contains(e.Text, "eC1hY2Nlc3MtdG9rZW46dG9rLXNlY3JldC0x") {
					t.Fatal("token leaked", e)
				}
			}
		})
	}
}

// TestCheckoutRealAction: steps the native checkout can't do as asked,
// and -native=false, run the real action (here: no source, so it fails
// with the real action's error).
func TestCheckoutRealAction(t *testing.T) {
	for name, c := range map[string]struct {
		with  string
		event string
		cfg   Config
	}{
		"ssh-key":      {with: "{ssh-key: k}"},
		"sparse":       {with: "{sparse-checkout: a}"},
		"filter":       {with: "{filter: 'blob:none'}"},
		"lfs":          {with: "{lfs: true}"},
		"submodules":   {with: "{submodules: recursive}"},
		"pr target":    {with: "{}", event: "pull_request_target"},
		"workflow_run": {with: "{}", event: "workflow_run"},
		"no native":    {with: "{}", cfg: Config{NoNative: true}},
		"bad with":     {with: "{ref: \"${{ fromJSON('{') }}\"}"},
	} {
		t.Run(name, func(t *testing.T) {
			g := &fakeGit{}
			gh := map[string]any{"repository": "o/r", "event_name": c.event}
			res, rec := runCheckoutJob(t, checkoutHost(g), c.with, gh, c.cfg)
			if res.Conclusion != Failure || len(g.log) != 0 || !strings.Contains(annots(rec), "action") {
				t.Fatalf("%+v %v %s", res, g.log, annots(rec))
			}
		})
	}
}

func TestCheckoutAcceptsFalseInputs(t *testing.T) {
	g := &fakeGit{}
	res, rec := runCheckoutJob(t, checkoutHost(g), "{lfs: false, submodules: 'False', ssh-key: '', persist-credentials: false}", checkoutGitHub, Config{})
	if res.Conclusion != Success || len(g.log) == 0 || annots(rec) != "" {
		t.Fatalf("%+v %v %s", res, g.log, annots(rec))
	}
}

func TestCheckoutSubPathIsNotNative(t *testing.T) {
	g := &fakeGit{}
	h := checkoutHost(g)
	h.files["/acts/actions/checkout@v4/sub/action.yml"] = "runs: {using: composite, steps: [{shell: sh, run: show}]}"
	w := mustParse(t, "on: push\njobs:\n  a:\n    runs-on: x\n    steps:\n      - uses: actions/checkout/sub@v4\n")
	res := Run(context.Background(), Config{Host: h, Sink: &recorder{}, Workdir: "/w", Actions: fakeSource{}}, Request{Workflow: w, Job: w.Jobs[0]})
	if res.Conclusion != Success || len(g.log) != 0 {
		t.Fatalf("%+v %v", res, g.log)
	}
}

func TestCheckoutNoRepository(t *testing.T) {
	g := &fakeGit{}
	res, rec := runCheckoutJob(t, checkoutHost(g), "{}", map[string]any{}, Config{})
	if res.Conclusion != Success || len(g.log) != 0 || !strings.Contains(rec.logs(1), "the workspace is used as it is") {
		t.Fatalf("%+v %v %s", res, g.log, rec.logs(1))
	}
}

func TestCheckoutUnexpectedInput(t *testing.T) {
	g := &fakeGit{}
	res, rec := runCheckoutJob(t, checkoutHost(g), "{persist-credentials: false, bogus: 1, Ref: refs/heads/main}", checkoutGitHub, Config{})
	if res.Conclusion != Success || !strings.Contains(annots(rec), "Unexpected input(s) 'bogus', valid inputs are ['repository'") {
		t.Fatalf("%+v %s", res, annots(rec))
	}
}

func TestCheckoutErrors(t *testing.T) {
	for name, c := range map[string]struct {
		with string
		git  fakeGit
		want string
	}{
		"outside":    {with: "{path: ../x}", want: `path "../x" is outside the workspace`},
		"depth":      {with: "{fetch-depth: x}", want: `fetch-depth "x" is not a number`},
		"negative":   {with: "{fetch-depth: -1}", want: `fetch-depth "-1" is not a number`},
		"fetch":      {with: "{}", git: fakeGit{fail: "fetch"}, want: "git fetch exited with code 1"},
		"init":       {with: "{}", git: fakeGit{fail: "init"}, want: "git init exited with code 1"},
		"remote":     {with: "{}", git: fakeGit{fail: "remote"}, want: "git remote exited with code 1"},
		"checkout":   {with: "{}", git: fakeGit{fail: "checkout"}, want: "git checkout exited with code 1"},
		"config":     {with: "{}", git: fakeGit{fail: "config"}, want: "git config exited with code 1"},
		"clean":      {with: "{}", git: fakeGit{fail: "clean", clone: true}, want: "git clean exited with code 1"},
		"reset":      {with: "{}", git: fakeGit{fail: "reset", clone: true}, want: "git reset exited with code 1"},
		"rev-parse":  {with: "{persist-credentials: false, clean: false}", git: fakeGit{fail: "rev-parse"}, want: "git rev-parse exited with code 1"},
		"ls-remote":  {with: "{ref: dev}", git: fakeGit{fail: "ls-remote"}, want: "git ls-remote exited with code 1"},
		"no ref":     {with: "{ref: nope}", want: `https://github.com/o/r has no branch or tag "nope"`},
		"no git":     {with: "{}", git: fakeGit{absent: true}, want: "needs git on the box's PATH"},
		"no git out": {with: "{ref: dev}", git: fakeGit{absent: true}, want: "needs git on the box's PATH"},
	} {
		t.Run(name, func(t *testing.T) {
			g := c.git
			h := checkoutHost(&g)
			if g.clone {
				h.files["/w/.git/HEAD"] = "ref"
			}
			res, rec := runCheckoutJob(t, h, c.with, checkoutGitHub, Config{})
			if res.Conclusion != Failure || !strings.Contains(annots(rec), c.want) {
				t.Fatalf("%+v %s", res, annots(rec))
			}
		})
	}
}

func TestCheckoutMkdirFails(t *testing.T) {
	res, rec := runCheckoutJob(t, checkoutHost(&fakeGit{}), "{path: /fail}", checkoutGitHub, Config{})
	if res.Conclusion != Failure {
		t.Fatalf("%+v %s", res, annots(rec))
	}
}

func TestCheckoutPostFails(t *testing.T) {
	g := &fakeGit{}
	h := checkoutHost(g)
	n := 0
	h.dispatch = func(p Proc) script {
		if len(p.Args) > 3 && p.Args[3] == "--unset-all" {
			n++
			return func(context.Context, Proc, *fakeHost) (int, error) { return 1, nil }
		}
		return g.script(p)
	}
	res, rec := runCheckoutJob(t, h, "{}", checkoutGitHub, Config{})
	if res.Conclusion != Failure || n != 1 {
		t.Fatalf("%+v %d %s", res, n, annots(rec))
	}
}

func TestRegisterNativeTwice(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("no panic")
		}
	}()
	registerNative("Actions/Checkout", native{})
}
