package expr

import "testing"

func TestUsesStatus(t *testing.T) {
	for src, want := range map[string]bool{
		"always()":                                true,
		"github.ref == 'x' && failure()":          true,
		"!cancelled()":                            true,
		"contains(format('{0}', success()), 'x')": true,
		"fromJSON(x)[success()]":                  true,
		"(failure()).*":                           true,
		"github.ref == 'main'":                    false,
		"contains(github.ref, 'x')":               false,
		"x.y[0]":                                  false,
		"steps.*.outcome":                         false,
	} {
		n, err := Parse(src)
		if err != nil {
			t.Fatal(src, err)
		}
		if UsesStatus(n) != want {
			t.Errorf("%s: want %v", src, want)
		}
	}
}

func TestCondition(t *testing.T) {
	ctx := map[string]any{"github": map[string]any{"ref": "main"}}
	for name, c := range map[string]struct {
		src    string
		status string
		want   bool
	}{
		"implicit ok":       {"${{ github.ref == 'main' }}", "", true},
		"implicit false":    {"${{ github.ref == 'dev' }}", "success", false},
		"implicit failed":   {"${{ github.ref == 'main' }}", "failure", false},
		"always":            {"${{ always() }}", "failure", true},
		"failure":           {"${{ failure() }}", "failure", true},
		"failure on ok":     {"${{ failure() }}", "", false},
		"cancelled":         {"${{ cancelled() }}", "cancelled", true},
		"not cancelled":     {"${{ !cancelled() }}", "failure", true},
		"text is truthy":    {"x ${{ github.ref }}", "", true},
		"failure and other": {"${{ failure() && github.ref == 'dev' }}", "failure", false},
	} {
		tmpl, err := ParseTemplate(c.src)
		if err != nil {
			t.Fatal(err)
		}
		got, err := Condition(tmpl, &Env{Contexts: ctx, Status: c.status})
		if err != nil || got != c.want {
			t.Errorf("%s: %v %v", name, got, err)
		}
	}
	if ok, err := Condition(nil, &Env{Status: "failure"}); ok || err != nil {
		t.Fatal("nil on failure")
	}
	if ok, err := Condition(nil, nil); !ok || err != nil {
		t.Fatal("nil env")
	}
	bad, _ := ParseTemplate("${{ fromJSON('{') }}")
	if _, err := Condition(bad, nil); err == nil {
		t.Fatal("want error")
	}
}
