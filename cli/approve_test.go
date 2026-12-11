package cli

import (
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/env"
)

const deployYml = "on: workflow_dispatch\njobs:\n  a:\n    runs-on: x\n    environment: prod\n    steps:\n      - run: echo\n"

// RFC 007: a run for a protected environment waits; `runbox approve`
// lets it run, `runbox reject` fails it.
func TestApproveReject(t *testing.T) {
	f := newAPI(t, true)
	f.srv.Environments = env.Static{"prod": {Reviewers: []string{"me"}}}
	f.fs["deploy.yml"] = deployYml
	ids := make([]string, 2)
	for i := range ids {
		r := run(t, f.root(), "", "submit", "deploy.yml")
		ids[i] = strings.TrimSpace(strings.SplitN(r.stdout, "\n", 2)[0])
		if r := run(t, f.root(), "", "runs", ids[i]); !strings.Contains(r.stdout, "waiting") {
			t.Fatal(r)
		}
	}
	if r := run(t, f.root(), "", "approve", ids[0]); r.code != ExitOK || !strings.Contains(r.stdout, "queued") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "logs", "-f", ids[0]); r.code != ExitOK || !strings.Contains(r.stdout, "== run succeeded") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "reject", ids[1]); r.code != ExitOK || !strings.Contains(r.stdout, "failed") {
		t.Fatal(r)
	}
	if r := run(t, f.root(), "", "reject", ids[1]); r.code != ExitFail || !strings.Contains(r.stderr, "runbox reject") {
		t.Fatal(r)
	}
}
