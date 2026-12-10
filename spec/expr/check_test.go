package expr

import (
	"strings"
	"testing"
)

func checkSrc(t *testing.T, src string, scope *Scope) (*Type, []*Error) {
	t.Helper()
	n, err := Parse(src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return Check(n, scope)
}

func TestCheckOK(t *testing.T) {
	scope := &Scope{Status: true, Types: map[string]*Type{
		"matrix": ObjectOf(map[string]*Type{"os": String, "node": Number, "list": ListOf(String)}),
	}}
	for src, want := range map[string]string{
		"github.event.anything.deep": "any",
		"matrix.os":                  "string",
		"matrix.OS == 'x'":           "boolean",
		"matrix.list":                "list of string",
		"matrix.list[0]":             "string",
		"matrix.list.*":              "list of string",
		"steps.build.outputs.x":      "string",
		"steps.build.outputs":        "map of string",
		"needs.a.result":             "string",
		"env.*":                      "list of string",
		"github.x.*.name":            "list of any",
		"matrix.list.*.length":       "list of any",
		"fromJSON('[1]')[0]":         "any",
		"success() || failure()":     "boolean",
		"matrix.os || 'x'":           "string",
		"matrix.os || 1":             "any",
		"matrix[matrix.os]":          "any",
		"env[matrix.os]":             "string",
		"'a' < 'b' && 1":             "any",
		"!matrix.list":               "boolean",
		"format('{0}', 1)":           "string",
		"null":                       "null",
		"true":                       "boolean",
		"1":                          "number",
		"steps.x.outputs.y < 1":      "boolean",
		"github.x[1]":                "any",
		"matrix.list.*.x.*":          "list of any",
	} {
		typ, errs := checkSrc(t, src, scope)
		if len(errs) != 0 || typ.String() != want {
			t.Errorf("%s: %v %v, want %s", src, typ, errs, want)
		}
	}
}

func TestCheckErrors(t *testing.T) {
	scope := &Scope{Allowed: []string{"github", "matrix", "env"}, Types: map[string]*Type{
		"matrix": ObjectOf(map[string]*Type{"os": String, "list": ListOf(String)}),
	}}
	for src, want := range map[string]struct {
		pos int
		msg string
	}{
		"matrix.oss":      {7, `matrix has no property "oss" (known: list, os)`},
		"secrets.x":       {0, `context "secrets" is not available here (allowed: github, matrix, env)`},
		"nope.x":          {0, `unknown context "nope"`},
		"success":         {0, "success is a function: call it as success()"},
		"success()":       {0, `success() is only allowed in "if"`},
		"contains('a')":   {0, "contains takes 2 arguments, got 1"},
		"join()":          {0, "join takes 1 to 2 arguments, got 0"},
		"format()":        {0, "format takes at least 1 arguments, got 0"},
		"nofn(1)":         {0, "unknown function nofn (known: "},
		"fromJSON(1)":     {9, "fromJSON argument 1: want a string, got a number"},
		"matrix.os.x":     {10, "matrix.os is a string, it has no properties"},
		"matrix.os.*":     {9, `matrix.os is a string: ".*" needs a list or object`},
		"matrix.list < 1": {0, "matrix.list is a list of string: < compares numbers or strings"},
		"1 >= matrix.*":   {5, "matrix.* is a list of any: >= compares numbers or strings"},
	} {
		_, errs := checkSrc(t, src, scope)
		if len(errs) == 0 || errs[0].Pos != want.pos || !strings.Contains(errs[0].Msg, want.msg) {
			t.Errorf("%s: got %v, want %d %q", src, errs, want.pos, want.msg)
		}
	}
	if _, errs := Check(badNode{}, nil); len(errs) != 1 {
		t.Fatal("unknown node")
	}
}

func TestCheckSortsErrors(t *testing.T) {
	_, errs := checkSrc(t, "nofn(nope.x) || bad.y", nil)
	if len(errs) != 3 || errs[0].Pos != 0 || errs[1].Pos != 5 || errs[2].Pos != 16 {
		t.Fatalf("%v", errs)
	}
}

func TestDescribeNode(t *testing.T) {
	for src, want := range map[string]string{"a.b[c]": "a.b[...]", "a.*": "a.*", "f()": "f()", "1": "the expression"} {
		n, _ := Parse(src)
		if got := describeNode(n); got != want {
			t.Errorf("%s: %s", src, got)
		}
	}
}

func TestContextRegistry(t *testing.T) {
	RegisterContext("ZZctx", ObjectOf(map[string]*Type{"v": Number}))
	if typ, errs := checkSrc(t, "zzctx.v", nil); len(errs) != 0 || typ != Number {
		t.Fatal(typ, errs)
	}
	if !strings.Contains(strings.Join(Contexts(), ","), "zzctx") {
		t.Fatal(Contexts())
	}
	defer func() {
		if recover() == nil {
			t.Fatal("duplicate must panic")
		}
	}()
	RegisterContext("zzctx", Any)
}

func TestTypeStrings(t *testing.T) {
	if MapOf(nil).String() != "map of any" || ObjectOf(nil).String() != "object" || ListOf(nil).String() != "list of any" {
		t.Fatal("strings")
	}
}

func TestCheckEdges(t *testing.T) {
	if _, errs := checkSrc(t, "format('{0}{1}', 'a', 1)", nil); len(errs) != 0 {
		t.Fatal(errs)
	}
	if _, errs := checkSrc(t, "hashFiles('a', 1)", nil); len(errs) != 1 || errs[0].Pos != 15 {
		t.Fatal(errs)
	}
	if _, errs := checkSrc(t, "true.x", nil); len(errs) != 1 || errs[0].Pos != 5 {
		t.Fatal(errs)
	}
	if typ, errs := checkSrc(t, "fromJSON('[]').x", nil); len(errs) != 0 || typ != Any {
		t.Fatal(typ, errs)
	}
	if _, errs := checkSrc(t, "env.*.x < (1 == 1)", nil); len(errs) != 1 || errs[0].Pos != 0 {
		t.Fatal(errs)
	}
	if _, errs := checkSrc(t, "(1 == 1).x", &Scope{}); len(errs) != 1 || !strings.Contains(errs[0].Msg, "boolean") {
		t.Fatal(errs)
	}
	if Start(&Binary{L: &Literal{At: 3}}) != 3 || Start(&Index{X: &Ident{At: 1}}) != 1 || Start(&Star{X: &Ident{At: 2}}) != 2 {
		t.Fatal("start")
	}
}
