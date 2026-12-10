package eval

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

func tmpl(t *testing.T, s string) *expr.Template {
	t.Helper()
	x, err := expr.ParseTemplate(s)
	if err != nil {
		t.Fatal(err)
	}
	return x
}

var env = &expr.Env{Contexts: map[string]any{"x": map[string]any{"n": 2.0, "s": "hi", "b": true}}}

func TestCond(t *testing.T) {
	if ok, err := Cond(nil, &expr.Env{Status: "failure"}); ok || err != nil {
		t.Fatal("nil if on failure")
	}
	if ok, err := Cond(&spec.String{Value: "x"}, env); !ok || err != nil {
		t.Fatal("no expr")
	}
	if ok, err := Cond(&spec.String{Expr: tmpl(t, "${{ x.n == 3 }}")}, env); ok || err != nil {
		t.Fatal("false")
	}
}

func TestValues(t *testing.T) {
	if v, err := Text("${{ x.n }}", env); err != nil || v != 2.0 {
		t.Fatal(v, err)
	}
	if _, err := Text("${{ (", env); err == nil {
		t.Fatal("want parse error")
	}
	if s, err := String(spec.String{Expr: tmpl(t, "a-${{ x.s }}")}, env); err != nil || s != "a-hi" {
		t.Fatal(s, err)
	}
	if _, err := String(spec.String{Expr: tmpl(t, "${{ fromJSON('{') }}")}, env); err == nil {
		t.Fatal("want error")
	}
	m, err := Map(map[string]spec.String{"a": {Value: "1"}, "b": {Expr: tmpl(t, "${{ x.s }}")}}, env)
	if err != nil || m["a"] != "1" || m["b"] != "hi" {
		t.Fatal(m, err)
	}
	if _, err := Map(map[string]spec.String{"a": {Expr: tmpl(t, "${{ fromJSON('{') }}")}}, env); err == nil || !strings.HasPrefix(err.Error(), "a: ") {
		t.Fatal(err)
	}
}

func TestBoolNumber(t *testing.T) {
	if b, err := Bool(spec.Bool{Expr: tmpl(t, "${{ x.b }}")}, env); !b || err != nil {
		t.Fatal(b, err)
	}
	if _, err := Bool(spec.Bool{Expr: tmpl(t, "${{ fromJSON('{') }}")}, env); err == nil {
		t.Fatal("want error")
	}
	if b, err := OptBool(nil, env, true); !b || err != nil {
		t.Fatal("default")
	}
	if b, err := OptBool(&spec.Bool{Value: false}, env, true); b || err != nil {
		t.Fatal("set")
	}
}

func TestNumber(t *testing.T) {
	if n, err := Number(spec.Number{Expr: tmpl(t, "${{ x.n }}")}, env); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	if _, err := Number(spec.Number{Expr: tmpl(t, "${{ x.s }}")}, env); err == nil || !strings.Contains(err.Error(), "not a number") {
		t.Fatal(err)
	}
	if _, err := Number(spec.Number{Expr: tmpl(t, "${{ fromJSON('{') }}")}, env); err == nil {
		t.Fatal("want error")
	}
}

func TestTimeout(t *testing.T) {
	if d, err := Timeout(nil, env, time.Hour); d != time.Hour || err != nil {
		t.Fatal(d, err)
	}
	if d, err := Timeout(&spec.Number{Value: 2}, env, 0); d != 2*time.Minute || err != nil {
		t.Fatal(d, err)
	}
	if _, err := Timeout(&spec.Number{Value: 0}, env, 0); err == nil {
		t.Fatal("zero")
	}
	if _, err := Timeout(&spec.Number{Expr: tmpl(t, "${{ x.s }}")}, env, 0); err == nil {
		t.Fatal("nan")
	}
}

func TestRetry(t *testing.T) {
	if p, err := RetryOf(nil, env); p.Attempts != 1 || err != nil || !p.Retries(5) {
		t.Fatal(p, err)
	}
	p, err := RetryOf(&spec.Retry{Attempts: &spec.Number{Value: 3}, Backoff: spec.String{Value: "2s"}, On: []int{137}}, env)
	if err != nil || p.Attempts != 3 || p.Backoff != 2*time.Second || !p.Retries(137) || p.Retries(1) {
		t.Fatal(p, err)
	}
}

func TestRetryErrors(t *testing.T) {
	if p, _ := RetryOf(&spec.Retry{Attempts: &spec.Number{Value: 0}}, env); p.Attempts != 1 {
		t.Fatal(p)
	}
	if _, err := RetryOf(&spec.Retry{Backoff: spec.String{Value: "soon"}}, env); err == nil || !strings.Contains(err.Error(), "retry.backoff") {
		t.Fatal(err)
	}
	if _, err := RetryOf(&spec.Retry{Attempts: &spec.Number{Expr: tmpl(t, "${{ x.s }}")}}, env); err == nil {
		t.Fatal("attempts")
	}
}

func TestSleep(t *testing.T) {
	if err := Sleep(context.Background(), 0); err != nil {
		t.Fatal(err)
	}
	if err := Sleep(context.Background(), time.Microsecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Sleep(ctx, time.Hour); err == nil {
		t.Fatal("want cancelled")
	}
}
