package expr

import (
	"errors"
	"math"
	"strings"
	"testing"
)

func testEnv() *Env {
	ctx, _ := Normalize(map[string]any{
		"github": map[string]any{
			"event_name": "push", "ref": "refs/heads/main", "run_number": 7,
			"event": map[string]any{"issue": map[string]any{"labels": []any{
				map[string]any{"name": "bug"}, map[string]any{"name": "ui"}, map[string]any{"other": 1},
			}}},
		},
		"matrix": map[string]any{"os": "ubuntu", "node": 20},
		"env":    map[string]any{"Name": "Mona", "EMPTY": ""},
		"steps":  map[string]any{"build": map[string]any{"outputs": map[string]any{"list": `["a","b"]`}}},
		"obj":    map[string]any{"b": 2, "a": 1},
		"list":   []any{"x", "Y", 3},
	})
	return &Env{Contexts: ctx.(map[string]any), Status: "success",
		HashFiles: func(p []string) (string, error) { return "h:" + strings.Join(p, "+"), nil }}
}

func mustEval(t *testing.T, src string, env *Env) any {
	t.Helper()
	n, err := Parse(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	v, err := Eval(n, env)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return v
}

func TestEvalGitHubExamples(t *testing.T) {
	env := testEnv()
	for src, want := range map[string]any{
		"github.event_name == 'PUSH'":                                           true, // case-insensitive
		"github.ref != 'refs/heads/main'":                                       false,
		"contains(github.event.issue.labels.*.name, 'bug')":                     true,
		"contains('Hello world', 'llo')":                                        true,
		"contains(fromJSON('[\"push\", \"pull_request\"]'), github.event_name)": true,
		"startsWith('Hello world', 'he')":                                       true,
		"endsWith('Hello world', 'LD')":                                         true,
		"format('Hello {0} {1} {2}', 'Mona', 'the', 'Octocat')":                 "Hello Mona the Octocat",
		"format('{{Hello {0} {1} {2}!}}', 'Mona', 'the', 'Octocat')":            "{Hello Mona the Octocat!}",
		"join(github.event.issue.labels.*.name, ', ')":                          "bug, ui",
		"join('abc')":                           "abc",
		"join(list)":                            "x,Y,3",
		"toJSON(matrix.node)":                   "20",
		"fromJSON('{\"a\": [1]}').a[0]":         1.0,
		"fromJSON(steps.build.outputs.list)[1]": "b",
		"hashFiles('**/go.sum', 'x')":           "h:**/go.sum+x",
		"env.name":                              "Mona", // keys case-insensitive
		"env.EMPTY || 'default'":                "default",
		"matrix.os && matrix.node":              20.0,
		"null && x":                             nil,
		"!env.EMPTY":                            true,
		"list[1]":                               "Y",
		"list[5]":                               nil,
		"list[0.5]":                             nil,
		"list.x":                                nil,
		"obj.*":                                 []any{1.0, 2.0},
		"list.*":                                []any{"x", "Y", 3.0},
		"github.event.issue.labels[*].name":     []any{"bug", "ui"},
		"nope.x":                                nil,
		"1 < 2 && 'a' < 'B' && '2' > 1 && 0x10 == 16":             true,
		"'abc' == 'ABC' && null == null && 1 == '1' && true == 1": true,
		"list == list && obj == obj && list != obj":               true,
		"success() && !failure() && !cancelled() && always()":     true,
		"github.run_number >= 7 && github.run_number <= 7":        true,
		"'x' < list": false,
		"'a' > 'b'":  false,
	} {
		got := mustEval(t, src, env)
		if !deepEqual(got, want) {
			t.Errorf("%s = %#v, want %#v", src, got, want)
		}
	}
}

func deepEqual(a, b any) bool {
	la, ok1 := a.([]any)
	lb, ok2 := b.([]any)
	if ok1 && ok2 {
		if len(la) != len(lb) {
			return false
		}
		for i := range la {
			if !deepEqual(la[i], lb[i]) {
				return false
			}
		}
		return true
	}
	return a == b
}

func TestEvalNilEnv(t *testing.T) {
	if v := mustEval(t, "github.x", nil); v != nil {
		t.Fatal(v)
	}
	if v := mustEval(t, "success()", nil); v != true {
		t.Fatal(v)
	}
}

func TestEvalErrors(t *testing.T) {
	env := testEnv()
	env.HashFiles = nil
	for src, msg := range map[string]string{
		"nope()":                "unknown function",
		"contains('a')":         "wrong number",
		"fromJSON('{')":         "fromJSON",
		"hashFiles('x')":        "not available",
		"format('{0')":          "unbalanced \"{\"",
		"format('}')":           "unbalanced \"}\"",
		"format('{1}', 'a')":    "bad placeholder",
		"format('{x}')":         "bad placeholder",
		"format('{01}', 'a')":   "bad placeholder",
		"1 == 1 && nope()":      "unknown function",
		"nope() || 1":           "unknown function",
		"list[nope()]":          "unknown function",
		"nope()[0]":             "unknown function",
		"nope().*":              "unknown function",
		"!nope()":               "unknown function",
		"format('{0}', nope())": "unknown function",
	} {
		n, err := Parse(src)
		if err != nil {
			t.Fatalf("%s: %v", src, err)
		}
		_, err = Eval(n, env)
		var e *Error
		if !errors.As(err, &e) || !strings.Contains(e.Msg, msg) {
			t.Errorf("%s: got %v, want %q", src, err, msg)
		}
	}
	if _, err := Eval(badNode{}, nil); err == nil {
		t.Fatal("unknown node")
	}
}

type badNode struct{}

func (badNode) Pos() int { return 0 }

func TestCoercions(t *testing.T) {
	for _, c := range []struct {
		v   any
		num float64
		str string
		tr  bool
	}{
		{nil, 0, "", false}, {true, 1, "true", true}, {false, 0, "false", false},
		{1.5, 1.5, "1.5", true}, {0.0, 0, "0", false}, {"", 0, "", false}, {" 12 ", 12, " 12 ", true},
		{"0x1A", 26, "0x1A", true}, {[]any{}, math.NaN(), "Array", true}, {map[string]any{}, math.NaN(), "Object", true},
		{"abc", math.NaN(), "abc", true}, {math.Inf(1), math.Inf(1), "Infinity", true},
		{math.Inf(-1), math.Inf(-1), "-Infinity", true}, {math.NaN(), math.NaN(), "NaN", false},
		{"inf", math.NaN(), "inf", true}, {1e21, 1e21, "1000000000000000000000", true},
	} {
		n := ToNumber(c.v)
		if !(n == c.num || math.IsNaN(n) && math.IsNaN(c.num)) || ToString(c.v) != c.str || Truthy(c.v) != c.tr {
			t.Errorf("%#v: %v %q %v", c.v, n, ToString(c.v), Truthy(c.v))
		}
	}
	if Equal("x", 1.0) || Equal([]any{}, []any{}) || compare(OpLt, math.NaN(), 1.0) || !compare(OpGe, 2.0, 2.0) {
		t.Fatal("compare")
	}
	m := map[string]any{"a": 1.0}
	if !Equal(m, m) || Equal(m, map[string]any{"a": 1.0}) {
		t.Fatal("objects compare by reference")
	}
	if _, err := Normalize(func() {}); err == nil {
		t.Fatal("normalize func")
	}
	if KObject.String() != "object" || OpOr.String() != "||" {
		t.Fatal("names")
	}
}

func TestFuncRegistry(t *testing.T) {
	RegisterFunc(Func{Name: "zzTwice", Params: []Kind{KNumber}, MinArgs: 1, Result: Number,
		Call: func(_ *Env, a []any) (any, error) { return ToNumber(a[0]) * 2, nil }})
	if v := mustEval(t, "ZZTWICE(21)", nil); v != 42.0 {
		t.Fatal(v)
	}
	if fs := Funcs(); !strings.Contains(strings.Join(fs, ","), "zztwice") {
		t.Fatal(fs)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate must panic")
		}
	}()
	RegisterFunc(Func{Name: "ZZTWICE"})
}

func TestEvalEdges(t *testing.T) {
	env := testEnv()
	for src, want := range map[string]any{
		"contains(list, 'z')":           false,
		"github.event.issue.labels.*.*": []any{"bug", "ui", 1.0},
		"format('{0}{1}', 1, 2)":        "12",
	} {
		if got := mustEval(t, src, env); !deepEqual(got, want) {
			t.Errorf("%s = %#v", src, got)
		}
	}
}
