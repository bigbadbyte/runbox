package ledger

import (
	"errors"
	"reflect"
	"testing"

	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/store"
)

const deploys = `on: push
jobs:
  build: {runs-on: x, secrets: [A], steps: [{run: "true"}]}
  deploy: {runs-on: x, environment: prod, secrets: [B], steps: [{run: "true"}]}
  smoke: {runs-on: x, environment: prod, steps: [{run: "true"}]}
  odd: {runs-on: x, environment: "${{ github.ref }}", steps: [{run: "true"}]}
`

// RFC 007: jobs in an environment read its scope over the workflow's;
// the run's own values leave it out. Their secrets follow their own
// declarations (smoke declares none: all of them).
func TestValuesEnvironment(t *testing.T) {
	l, lease := valuesSetup(t, deploys)
	_, _ = l.Store.UpdateRun(bg, "r1", func(r *store.Run) error {
		r.Jobs = []store.Job{{Name: "build"}, {Name: "deploy", Environment: "prod"}, {Name: "smoke", Environment: "prod"},
			{Name: "odd", Environment: "refs/heads/x"}}
		return nil
	})
	vars, secrets := &kv.Layered{Store: l.Vars}, &kv.Layered{Store: l.Secrets}
	prod, _ := secrets.In(kv.Scope{Kind: kv.KindEnvironment, Name: "prod"})
	_ = prod.Set(bg, "B", "prod-B")
	prodv, _ := vars.In(kv.Scope{Kind: kv.KindEnvironment, Name: "prod"})
	_ = prodv.Set(bg, "REGION", "prod-eu")
	l.Vars, l.Secrets = vars, secrets
	v, err := l.Values(bg, lease)
	if err != nil || v.Vars["REGION"] != "eu" || v.Secrets["B"] != "s-B" || len(v.Environments) != 1 {
		t.Fatalf("%+v %v", v, err)
	}
	p := v.Environments["prod"]
	if p.Vars["REGION"] != "prod-eu" || !reflect.DeepEqual(p.Secrets, map[string]string{"A": "s-A", "B": "prod-B", "C": "s-C"}) {
		t.Fatalf("%+v", p)
	}
	l.Secrets = &kv.Layered{Store: broken{}}
	if _, err := l.Values(bg, lease); !errors.Is(err, errVault) {
		t.Fatal(err)
	}
}
