package expr

import (
	"errors"
	"testing"
)

func kinds(ts []token) []tokKind {
	out := make([]tokKind, len(ts))
	for i, t := range ts {
		out[i] = t.kind
	}
	return out
}

func TestLexTokens(t *testing.T) {
	ts, err := lex("a.b[0] == 'x''y' && !c || d.*.e != null <= >= < > ( , ) true -1.5 0xff")
	if err != nil {
		t.Fatal(err)
	}
	want := []tokKind{tIdent, tDot, tIdent, tLBracket, tNumber, tRBracket, tEq, tString, tAnd, tNot, tIdent,
		tOr, tIdent, tDot, tStar, tDot, tIdent, tNe, tNull, tLe, tGe, tLt, tGt, tLParen, tComma, tRParen,
		tBool, tNumber, tNumber, tEOF}
	got := kinds(ts)
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("token %d: got %v want %v (%v)", i, got[i], want[i], got)
		}
	}
	if ts[7].val != "x'y" || ts[26].val != true || ts[27].val != -1.5 || ts[28].val != 255.0 {
		t.Fatalf("values: %v %v %v %v", ts[7].val, ts[26].val, ts[27].val, ts[28].val)
	}
	if ts[2].pos != 2 || ts[2].text != "b" {
		t.Fatalf("pos %+v", ts[2])
	}
}

func TestLexIdentWithDash(t *testing.T) {
	ts, err := lex("steps.my-step.outputs.x_1")
	if err != nil || ts[2].text != "my-step" || ts[6].text != "x_1" {
		t.Fatalf("%v %+v", err, ts)
	}
}

func TestLexNumbers(t *testing.T) {
	for src, want := range map[string]float64{"1": 1, "1.5": 1.5, "-2": -2, "2e3": 2000, "1e-2": 0.01, "-0x10": -16, ".5": 0.5} {
		ts, err := lex(src)
		if err != nil || ts[0].kind != tNumber || ts[0].val != want {
			t.Errorf("%s: %v %+v", src, err, ts)
		}
	}
}

func TestLexErrors(t *testing.T) {
	for src, pos := range map[string]int{"'abc": 0, "a # b": 2, "1x": 0, "0xzz": 0, "1_0": 0, "a = b": 2, "a & b": 2} {
		_, err := lex(src)
		var e *Error
		if !errors.As(err, &e) || e.Pos != pos {
			t.Errorf("%q: got %v, want error at %d", src, err, pos)
		}
	}
	if (&Error{Pos: 2, Msg: "m"}).Error() != "col 3: m" {
		t.Fatal("format")
	}
}
