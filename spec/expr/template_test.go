package expr

import (
	"strings"
	"testing"
)

func TestTemplate(t *testing.T) {
	tp, err := ParseTemplate("echo ${{ env.name }}-${{ format('{0}}}', 'x') }} done")
	if err != nil {
		t.Fatal(err)
	}
	if len(tp.Parts) != 5 || tp.IsExpr() || !tp.HasExpr() || tp.Parts[1].Src != "env.name" || tp.Parts[1].Pos != 8 {
		t.Fatalf("%+v", tp.Parts)
	}
	v, err := EvalTemplate(tp, testEnv())
	if err != nil || v != "echo Mona-x} done" {
		t.Fatalf("%v %q", err, v)
	}
	lone, _ := ParseTemplate("${{ matrix.node }}")
	if v, _ := EvalTemplate(lone, testEnv()); !lone.IsExpr() || v != 20.0 {
		t.Fatalf("%v", v)
	}
	plainT, _ := ParseTemplate("no expr")
	if plainT.HasExpr() || plainT.IsExpr() {
		t.Fatal("plain")
	}
	if v, _ := EvalTemplate(plainT, nil); v != "no expr" {
		t.Fatal(v)
	}
	if bad, _ := ParseTemplate("a ${{ nope() }}"); bad != nil {
		if _, err := EvalTemplate(bad, nil); err == nil {
			t.Fatal("eval error")
		}
	}
}

func TestTemplateErrors(t *testing.T) {
	for src, pos := range map[string]int{"x ${{ a": 2, "${{ a == }}": 9, "ab ${{ 'x }}": 3} {
		_, err := ParseTemplate(src)
		e, ok := err.(*Error)
		if !ok || e.Pos != pos {
			t.Errorf("%q: %v, want at %d", src, err, pos)
		}
	}
}

func TestCheckTemplate(t *testing.T) {
	tp, _ := ParseTemplate("run ${{ env.x }} ${{ nope.y }}")
	typ, errs := CheckTemplate(tp, nil)
	if typ != String || len(errs) != 1 || errs[0].Pos != 21 || !strings.Contains(errs[0].Msg, "nope") {
		t.Fatalf("%v %v", typ, errs)
	}
	lone, _ := ParseTemplate("${{ 1 }}")
	if typ, _ := CheckTemplate(lone, nil); typ != Number {
		t.Fatal(typ)
	}
}
