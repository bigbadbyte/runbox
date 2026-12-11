package agent

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// TestContainerEnv: container.env is the box's environment (as on GitHub):
// the steps see it, job env wins over it, and the env context lacks it.
func TestContainerEnv(t *testing.T) {
	src := `on: push
jobs:
  a:
    runs-on: x
    container: {image: i, env: {BOX: "b-${{ github.ref }}", SHARED: box}}
    env: {SHARED: job}
    outputs: {ctx: "${{ env.BOX }}"}
    steps: [{run: x}]
`
	h := newHost()
	h.scripts["x"] = ok()
	res, rec := runWorkflow(t, context.Background(), src, h, Config{BaseEnv: map[string]string{"SHARED": "base"}})
	env := h.started[0].Env
	if res.Conclusion != Success || !slices.Contains(env, "BOX=b-main") || !slices.Contains(env, "SHARED=job") || res.Outputs["ctx"] != "" {
		t.Fatalf("%+v %v %s", res, env, annots(rec))
	}
	bad := strings.Replace(src, `"b-${{ github.ref }}"`, `"${{ fromJSON('{') }}"`, 1)
	if res, rec := runWorkflow(t, context.Background(), bad, newHost(), Config{}); res.Conclusion != Failure ||
		!strings.Contains(annots(rec), "container.env") {
		t.Fatalf("%+v %s", res, annots(rec))
	}
}
