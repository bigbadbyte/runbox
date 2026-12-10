package plan

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// evalWith evaluates templates with these contexts.
func evalWith(ctx map[string]any) Eval {
	return func(s string) (any, error) {
		t, err := expr.ParseTemplate(s)
		if err != nil {
			return nil, err
		}
		return expr.EvalTemplate(t, &expr.Env{Contexts: ctx})
	}
}

func strategy(t *testing.T, matrix string) *spec.Strategy {
	t.Helper()
	src := "on: push\njobs:\n  a:\n    runs-on: x\n    strategy:\n      matrix: " + matrix + "\n    steps: [{run: a}]\n"
	return parse(t, src).Job("a").Strategy
}

func names(cs []Combo) string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name()
	}
	return strings.Join(out, " ")
}

var inputs = map[string]any{"inputs": map[string]any{
	"m":    `{"os": ["l", "w"], "include": [{"os": "m"}]}`,
	"list": `[{"go": "1"}, {"go": "2", "os": "l"}]`,
	"dims": `["a", "b"]`,
}}

// Expected results follow GitHub's documented matrix examples
// (docs.github.com, "Using a matrix for your jobs").
func TestExpand(t *testing.T) {
	for name, c := range map[string]struct{ matrix, want string }{
		"product": {"{os: [ubuntu, windows], node: [14, 16]}", "(ubuntu, 14) (ubuntu, 16) (windows, 14) (windows, 16)"},
		"exclude": {"{os: [macos, windows], version: [12, 14, 16], environment: [staging, production], " +
			"exclude: [{os: macos, version: 12, environment: production}, {os: windows, version: 16}]}",
			"(macos, 12, staging) (macos, 14, staging) (macos, 14, production) (macos, 16, staging) (macos, 16, production) " +
				"(windows, 12, staging) (windows, 12, production) (windows, 14, staging) (windows, 14, production)"},
		// GitHub's include example: fruit/animal + color, shape, size.
		"include": {"{fruit: [apple, pear], animal: [cat, dog], include: [{color: green}, {color: pink, animal: cat}, " +
			"{fruit: apple, shape: circle}, {fruit: banana}, {fruit: banana, animal: cat}]}",
			"(apple, cat, pink, circle) (apple, dog, green, circle) (pear, cat, pink) (pear, dog, green) " +
				"(banana) (banana, cat)"},
		"include only": {"{include: [{site: prod, dc: a}, {site: dev}]}", "(a, prod) (dev)"},
		"objects":      {"{cfg: [{a: 1}]}", `({"a":1})`},
		"whole expr":   {`"${{ fromJSON(inputs.m) }}"`, "(l) (w) (m)"},
		"from":         {`{from: "${{ fromJSON(inputs.list) }}"}`, "(1) (2, l)"},
		"from + excl":  {`{from: "${{ fromJSON(inputs.list) }}", exclude: [{go: "1"}]}`, "(2, l)"},
		"dim expr":     {`{x: "${{ fromJSON(inputs.dims) }}", y: [1]}`, "(a, 1) (b, 1)"},
		"include expr": {`{os: [l], include: "${{ fromJSON(inputs.list) }}"}`, "(l, 2)"}, // the second entry overwrites go, an added value
	} {
		t.Run(name, func(t *testing.T) {
			cs, err := Expand(strategy(t, c.matrix), evalWith(inputs))
			if err != nil || names(cs) != c.want {
				t.Fatalf("%v\n got %s\nwant %s", err, names(cs), c.want)
			}
		})
	}
}

func TestExpandValues(t *testing.T) {
	cs, err := Expand(strategy(t, "{os: [l], include: [{os: l, extra: {k: v}}]}"), evalWith(nil))
	if err != nil || len(cs) != 1 || cs[0].Values["extra"].(map[string]any)["k"] != "v" || cs[0].Values["os"] != "l" {
		t.Fatalf("%v %+v", err, cs)
	}
	cs, err = Expand(nil, nil)
	if err != nil || len(cs) != 1 || cs[0].Name() != "" {
		t.Fatal(cs, err)
	}
	cs, err = Expand(&spec.Strategy{}, nil)
	if err != nil || len(cs) != 1 {
		t.Fatal(cs, err)
	}
}

func TestExpandErrors(t *testing.T) {
	big := fmt.Sprintf("{a: [%s], b: [%s]}", seq(20), seq(20))
	for name, c := range map[string]struct {
		matrix string
		want   error
		msg    string
	}{
		"empty":       {"{os: [a], exclude: [{os: a}]}", ErrEmptyMatrix, ""},
		"empty dims":  {"{os: []}", ErrEmptyMatrix, ""},
		"too many":    {big, ErrTooMany, ""},
		"include big": {fmt.Sprintf("{a: [%s], include: [{a: x}]}", seq(256)), ErrTooMany, ""},
		"expr scalar": {`"${{ inputs.dims }}"`, ErrBadMatrix, "gave a string, want an object"},
		"dim scalar":  {`{x: "${{ inputs.dims }}"}`, ErrBadMatrix, "dimension \"x\" is a string"},
		"from scalar": {`{from: "${{ 1 }}"}`, ErrBadMatrix, "from is a number"},
		"from items":  {`{from: "${{ fromJSON('[1]') }}"}`, ErrBadMatrix, "from has a number"},
		"incl items":  {`{include: "${{ fromJSON('[null]') }}"}`, ErrBadMatrix, "include has null"},
		"eval error":  {`{x: "${{ fromJSON('{') }}"}`, nil, "fromJSON"},
		"whole error": {`"${{ fromJSON('{') }}"`, nil, "fromJSON"},
		"from error":  {`{from: "${{ fromJSON('{') }}"}`, nil, "fromJSON"},
		"deep error":  {`{x: [{a: "${{ fromJSON('{') }}"}]}`, nil, "fromJSON"},
		"list error":  {`{x: [["${{ fromJSON('{') }}"]]}`, nil, "fromJSON"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := Expand(strategy(t, c.matrix), evalWith(inputs))
			if err == nil || c.want != nil && !errors.Is(err, c.want) || !strings.Contains(err.Error(), c.msg) {
				t.Fatalf("%v", err)
			}
		})
	}
}

func TestKindAndDisplay(t *testing.T) {
	for v, want := range map[any]string{true: "a boolean", "s": "a string", 1.0: "a number"} {
		if kind(v) != want {
			t.Error(v)
		}
	}
	if kind([]any{}) != "a list" || kind(map[string]any{}) != "an object" || display([]any{1.0}) != "[1]" || display(true) != "true" {
		t.Fatal("kind/display")
	}
}

func seq(n int) string {
	s := make([]string, n)
	for i := range s {
		s[i] = fmt.Sprint(i)
	}
	return strings.Join(s, ", ")
}
