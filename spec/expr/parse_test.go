package expr

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

// show prints an AST in prefix form.
func show(n Node) string {
	switch n := n.(type) {
	case *Literal:
		if s, ok := n.Val.(string); ok {
			return "'" + s + "'"
		}
		return fmt.Sprint(n.Val)
	case *Ident:
		return n.Name
	case *Index:
		return "(idx " + show(n.X) + " " + show(n.Key) + ")"
	case *Star:
		return "(* " + show(n.X) + ")"
	case *Call:
		var a []string
		for _, x := range n.Args {
			a = append(a, show(x))
		}
		return "(" + n.Name + " " + strings.Join(a, " ") + ")"
	case *Unary:
		return "(" + n.Op.String() + " " + show(n.X) + ")"
	case *Binary:
		return "(" + n.Op.String() + " " + show(n.L) + " " + show(n.R) + ")"
	}
	return "?"
}

func TestParse(t *testing.T) {
	for src, want := range map[string]string{
		"github.event_name == 'push'":       "(== (idx github 'event_name') 'push')",
		"a || b && c":                       "(|| a (&& b c))",
		"(a || b) && c":                     "(&& (|| a b) c)",
		"!a == b":                           "(== (! a) b)",
		"!!a":                               "(! (! a))",
		"a < 1 == b >= 2":                   "(== (< a 1) (>= b 2))",
		"a != b || c <= d && e > f":         "(|| (!= a b) (&& (<= c d) (> e f)))",
		"contains(github.ref, 'refs/tags')": "(contains (idx github 'ref') 'refs/tags')",
		"success()":                         "(success )",
		"steps.build.outputs['out-1']":      "(idx (idx (idx steps 'build') 'outputs') 'out-1')",
		"matrix[format('{0}', x)]":          "(idx matrix (format '{0}' x))",
		"github.event.issue.labels.*.name":  "(idx (* (idx (idx (idx github 'event') 'issue') 'labels')) 'name')",
		"a[*].b":                            "(idx (* a) 'b')",
		"x.true.null":                       "(idx (idx x 'true') 'null')",
		"null":                              "<nil>",
		"1.5":                               "1.5",
	} {
		n, err := Parse(src)
		if err != nil {
			t.Errorf("%s: %v", src, err)
			continue
		}
		if got := show(n); got != want {
			t.Errorf("%s:\n got %s\nwant %s", src, got, want)
		}
	}
}

func TestParsePositions(t *testing.T) {
	n, err := Parse("a.b == fn(c)")
	if err != nil {
		t.Fatal(err)
	}
	b := n.(*Binary)
	if b.Pos() != 4 || b.L.Pos() != 2 || b.R.Pos() != 7 || b.L.(*Index).X.Pos() != 0 {
		t.Fatalf("%d %d %d", b.Pos(), b.L.Pos(), b.R.Pos())
	}
	n, _ = Parse("!x[*]")
	if n.Pos() != 0 || n.(*Unary).X.Pos() != 2 || (&Literal{At: 3}).Pos() != 3 || (&Call{At: 4}).Pos() != 4 {
		t.Fatal("positions")
	}
}

func TestParseErrors(t *testing.T) {
	for src, pos := range map[string]int{
		"":          0,
		"a ==":      4,
		"a b":       2,
		"a.":        2,
		"a.1":       1, // lexed as the number .1
		"a[1":       3,
		"a[*":       3,
		"(a":        2,
		"f(a b)":    4,
		"f(a,":      4,
		"'x":        0,
		")":         0,
		"a[]":       2,
		"!":         1,
		"f(,)":      2,
		"a || (b ]": 8,
	} {
		_, err := Parse(src)
		var e *Error
		if !errors.As(err, &e) || e.Pos != pos {
			t.Errorf("%q: got %v, want error at %d", src, err, pos)
		}
	}
}

func TestParseDepthLimit(t *testing.T) {
	for _, src := range []string{
		strings.Repeat("(", maxDepth+1) + "a" + strings.Repeat(")", maxDepth+1),
		strings.Repeat("!", maxDepth+1) + "a",
		strings.Repeat("f(", maxDepth+1) + "a" + strings.Repeat(")", maxDepth+1),
		"a" + strings.Repeat("[a", maxDepth+1) + strings.Repeat("]", maxDepth+1),
	} {
		if _, err := Parse(src); err == nil || !strings.Contains(err.Error(), "too deeply") {
			t.Errorf("%.20s...: %v", src, err)
		}
	}
	ok := strings.Repeat("(", maxDepth-1) + "a" + strings.Repeat(")", maxDepth-1)
	if _, err := Parse(ok); err != nil {
		t.Fatal(err)
	}
}
