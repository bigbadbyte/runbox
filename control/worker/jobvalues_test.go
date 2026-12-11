package worker

import (
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/control/ledger"
	"github.com/bigbadbyte/runbox/control/store"
)

// RFC 007: jobs in an environment get its values; a refused job is
// refused; others keep the run's.
func TestJobValues(t *testing.T) {
	run := store.Run{Jobs: []store.Job{{Name: "build"}, {Name: "deploy", Environment: "prod"},
		{Name: "bad", Environment: "prod", Refused: "ref refs/heads/dev is not allowed"}, {Name: "qa", Environment: "qa"}}}
	vals := ledger.Values{Environments: map[string]ledger.EnvValues{"prod": {Vars: map[string]string{"R": "p"}}}}
	got := jobValues(run, vals)
	if len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	d := got["deploy"]
	if d.Secrets == nil || len(d.Secrets) != 0 || d.Contexts["vars"].(map[string]any)["R"] != "p" || d.Refuse != nil {
		t.Fatalf("%+v", d)
	}
	if err := got["bad"].Refuse; err == nil || !strings.Contains(err.Error(), "environment prod: ref refs/heads/dev") {
		t.Fatal(err)
	}
	if s := orNone(map[string]string{"A": "a"}); s["A"] != "a" {
		t.Fatal(s)
	}
}
