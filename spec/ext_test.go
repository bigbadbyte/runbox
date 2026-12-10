package spec

import (
	"strings"
	"testing"
)

// withJob inserts job keys after runs-on in the minimal workflow.
func withJob(keys string) string {
	return strings.Replace(minimal, "runs-on: x", "runs-on: x\n    "+strings.ReplaceAll(keys, "\n", "\n    "), 1)
}

func withStep(keys string) string {
	return strings.Replace(minimal, "- run: echo", "- run: echo\n        "+strings.ReplaceAll(keys, "\n", "\n        "), 1)
}

// allExtensions sets every runbox job extension.
const allExtensions = `resources: {cpus: 2, memoryMB: 4096, diskMB: "${{ inputs.disk }}"}
sandbox: {preset: ci-build, backend: sysbox}
volumes: [{name: gocache, path: /root/.cache, readOnly: true}]
caches: [{key: "go-${{ hashFiles('go.sum') }}", paths: [~/go/pkg], restore-keys: go-}]
retry: {attempts: 3, backoff: 10s, on: [1, 137]}
secrets: [DEPLOY_KEY]
queue: {priority: 10, maxWaiting: 5}`

func TestExtensionsParse(t *testing.T) {
	w := mustParse(t, withJob(allExtensions))
	x := w.Job("a").Ext
	r, v, c := x.Retry, x.Volumes[0], x.Caches[0]
	expectAll(t, map[string]bool{
		"resources": x.Resources.CPUs.Value == 2 && x.Resources.MemoryMB.Value == 4096 && x.Resources.DiskMB.Expr != nil,
		"sandbox":   x.Sandbox.Preset.Value == "ci-build" && x.Sandbox.Backend.Value == "sysbox",
		"volume":    v.Name.Value == "gocache" && v.Path.Value == "/root/.cache" && v.ReadOnly.Value,
		"cache":     c.Key.Expr != nil && c.Paths[0].Value == "~/go/pkg" && c.RestoreKeys[0].Value == "go-",
		"retry":     r.Attempts.Value == 3 && r.Backoff.Value == "10s" && len(r.On) == 2 && r.On[1] == 137,
		"secrets":   len(x.Secrets) == 1 && x.Secrets[0].Value == "DEPLOY_KEY",
		"queue":     x.Queue.Priority.Value == 10 && x.Queue.MaxWaiting.Value == 5,
	})
	s := mustParse(t, withStep("retry: {attempts: 2}")).Job("a").Steps[0]
	if s.Retry.Attempts.Value != 2 {
		t.Fatalf("step retry %+v", s.Retry)
	}
	if mustParse(t, withJob("secrets: []")).Job("a").Ext.Secrets == nil {
		t.Fatal("an empty allow-list must differ from none")
	}
}

func TestExtensionErrors(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"resources key":  {withJob("resources: {gpus: 1}"), "resources: unknown key \"gpus\" (known: cpus, diskMB, memoryMB)"},
		"resources zero": {withJob("resources: {cpus: 0}"), "5:23: error: resources.cpus: must be > 0"},
		"resources nan":  {withJob("resources: {memoryMB: lots}"), "resources.memoryMB: want a number"},
		"preset": {withJob("sandbox: {preset: paranoid}"),
			"5:23: error: sandbox.preset: unknown preset \"paranoid\" (known: [ci-build hardened trusted untrusted])"},
		"sandbox key":    {withJob("sandbox: {runtime: x}"), "sandbox: unknown key \"runtime\""},
		"preset expr":    {withJob("sandbox: {preset: \"${{ inputs.p }}\"}"), "sandbox.preset: expressions are not allowed here"},
		"volume name":    {withJob("volumes: [{path: /x}]"), "volumes[]: needs name"},
		"volume list":    {withJob("volumes: {a: b}"), "volumes: want a list, got a mapping"},
		"volume ro":      {withJob("volumes: [{name: a, path: /x, readOnly: yes please}]"), "volumes[].readOnly: want true or false"},
		"cache key":      {withJob("caches: [{paths: [a]}]"), "caches[]: needs key"},
		"cache paths":    {withJob("caches: [{key: k}]"), "caches[]: needs paths"},
		"cache unknown":  {withJob("caches: [{key: k, paths: a, ttl: 1}]"), "caches[]: unknown key \"ttl\""},
		"retry attempts": {withJob("retry: {attempts: 0}"), "retry.attempts: want a whole number >= 1"},
		"retry frac":     {withJob("retry: {attempts: 1.5}"), "retry.attempts: want a whole number >= 1"},
		"retry backoff":  {withJob("retry: {backoff: soon}"), "retry.backoff: want a duration like 10s, got \"soon\""},
		"retry on":       {withJob("retry: {on: [1, 300]}"), "retry.on: want exit codes 0-255, got \"300\""},
		"step retry":     {withStep("retry: {tries: 2}"), "retry: unknown key \"tries\""},
		"secrets item":   {withJob("secrets: [[a]]"), "secrets: want a string, got a list"},
		"queue":          {withJob("queue: {maxWaiting: -1}"), "queue.maxWaiting: must be >= 0"},
		"queue key":      {withJob("queue: {order: fifo}"), "queue: unknown key \"order\""},
		"queue priority": {withJob("queue: {priority: high}"), "queue.priority: want a number"},
	} {
		t.Run(name, func(t *testing.T) { expectDiag(t, c.src, c.want) })
	}
}

func TestExpressionsInWorkflow(t *testing.T) {
	for name, c := range map[string]struct{ src, want string }{
		"syntax":         {withStep("env: {X: \"${{ a == }}\"}"), "7:28: error: expression: unexpected end of expression"},
		"if syntax":      {withStep("if: a =="), "7:17: error: if: expression: unexpected end"},
		"unknown ctx":    {withStep("env: {X: \"a ${{ nope.x }}\"}"), "7:25: error: expression: unknown context \"nope\""},
		"step if status": {withStep("env: {X: \"${{ success() }}\"}"), "success() is only allowed in \"if\""},
		"secrets in if":  {withStep("if: secrets.x"), "context \"secrets\" is not available here"},
		"wf env ctx":     {minimal + "env: {X: \"${{ env.Y }}\"}\n", "context \"env\" is not available here"},
		"name ctx":       {minimal + "run-name: \"${{ secrets.x }}\"\n", "context \"secrets\" is not available here"},
		"needs typo":     {withJob("if: needs.b.result == 'x'"), "needs has no property \"b\" (known: )"},
		"matrix typo":    {withJob("strategy: {matrix: {os: [a]}}\nname: ${{ matrix.oss }}"), "matrix has no property \"oss\" (known: os)"},
		"step later":     {minimal + "      - {id: s, run: \"${{ steps.t.outputs.x }}\"}\n      - {id: t, run: a}\n", "steps has no property \"t\""},
		"outputs steps":  {withJob("outputs: {v: \"${{ steps.nope.outputs.x }}\"}"), "steps has no property \"nope\""},
		"strategy ctx":   {withJob("strategy: {matrix: {os: [\"${{ matrix.x }}\"]}}"), "context \"matrix\" is not available here"},
		"value expr":     {withJob("strategy: {matrix: {include: [{a: \"${{ nope }}\"}]}}"), "unknown context \"nope\""},
		"block literal":  {withStep("env:\n  X: |\n    line\n    ${{ nope.y }}"), "10:17: error: expression: unknown context \"nope\""},
		"folded":         {withStep("env:\n  X: >\n    a\n    ${{ nope.y }}"), "8:14: error: expression: unknown context \"nope\""},
		"quoted":         {withStep("env: {X: 'a ${{ nope.y }}'}"), "7:25: error: expression: unknown context"},
	} {
		t.Run(name, func(t *testing.T) { expectDiag(t, c.src, c.want) })
	}
	for name, src := range map[string]string{
		"open matrix":   withJob("strategy: {matrix: {os: [a], include: [{x: 1}]}}\nname: ${{ matrix.x }}"),
		"matrix expr":   withJob("strategy: {matrix: \"${{ fromJSON(inputs.m) }}\"}\nname: ${{ matrix.x }}"),
		"matrix from":   withJob("strategy: {matrix: {from: \"${{ fromJSON(inputs.m) }}\"}}\nname: ${{ matrix.x }}"),
		"dim expr":      withJob("strategy: {matrix: {os: \"${{ fromJSON(inputs.m) }}\"}}\nname: ${{ matrix.x }}"),
		"earlier step":  minimal + "      - {id: s, run: a}\n      - run: ${{ steps.s.outputs.x }}\n",
		"outputs later": withJob("outputs: {v: \"${{ steps.s.outputs.x }}\"}") + "      - {id: s, run: a}\n",
		"job if status": withJob("if: always() && needs == needs"),
	} {
		t.Run(name, func(t *testing.T) { mustParse(t, src) })
	}
}
