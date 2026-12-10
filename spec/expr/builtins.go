package expr

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// GitHub's functions (docs: "Expressions" > "Functions").
func init() {
	for _, f := range []Func{
		{Name: "contains", Params: []Kind{KAny, KAny}, MinArgs: 2, Result: Bool, Call: fnContains},
		{Name: "startsWith", Params: []Kind{KAny, KAny}, MinArgs: 2, Result: Bool, Call: strPair(hasPrefixFold)},
		{Name: "endsWith", Params: []Kind{KAny, KAny}, MinArgs: 2, Result: Bool, Call: strPair(hasSuffixFold)},
		{Name: "format", Params: []Kind{KString, KAny}, MinArgs: 1, Variadic: true, Result: String, Call: fnFormat},
		{Name: "join", Params: []Kind{KAny, KString}, MinArgs: 1, Result: String, Call: fnJoin},
		{Name: "toJSON", Params: []Kind{KAny}, MinArgs: 1, Result: String, Call: fnToJSON},
		{Name: "fromJSON", Params: []Kind{KString}, MinArgs: 1, Result: Any, Call: fnFromJSON},
		{Name: "hashFiles", Params: []Kind{KString}, MinArgs: 1, Variadic: true, Result: String, Call: fnHashFiles},
		{Name: "success", Status: true, Result: Bool, Call: status(func(s string) bool { return s == "" || s == "success" })},
		{Name: "failure", Status: true, Result: Bool, Call: status(func(s string) bool { return s == "failure" })},
		{Name: "cancelled", Status: true, Result: Bool, Call: status(func(s string) bool { return s == "cancelled" })},
		{Name: "always", Status: true, Result: Bool, Call: status(func(string) bool { return true })},
	} {
		RegisterFunc(f)
	}
}

func hasPrefixFold(s, p string) bool {
	return len(s) >= len(p) && strings.EqualFold(s[:len(p)], p)
}

func hasSuffixFold(s, p string) bool {
	return len(s) >= len(p) && strings.EqualFold(s[len(s)-len(p):], p)
}

func strPair(f func(a, b string) bool) func(*Env, []any) (any, error) {
	return func(_ *Env, a []any) (any, error) { return f(ToString(a[0]), ToString(a[1])), nil }
}

func status(f func(string) bool) func(*Env, []any) (any, error) {
	return func(e *Env, _ []any) (any, error) { return f(e.Status), nil }
}

// contains(search, item): a list holding an equal item, or a string holding
// the item as a substring (case-insensitive).
func fnContains(_ *Env, a []any) (any, error) {
	switch s := plain(a[0]).(type) {
	case []any:
		for _, x := range s {
			if Equal(x, a[1]) {
				return true, nil
			}
		}
		return false, nil
	}
	return strings.Contains(strings.ToLower(ToString(a[0])), strings.ToLower(ToString(a[1]))), nil
}

// format('{0} {{x}}', v): {N} replaced, {{ and }} escape braces.
func fnFormat(_ *Env, a []any) (any, error) {
	f := ToString(a[0])
	var b strings.Builder
	for i := 0; i < len(f); i++ {
		c := f[i]
		if (c == '{' || c == '}') && i+1 < len(f) && f[i+1] == c {
			b.WriteByte(c)
			i++
			continue
		}
		if c == '}' {
			return nil, errors.New("format: unbalanced \"}\"")
		}
		if c != '{' {
			b.WriteByte(c)
			continue
		}
		end := strings.IndexByte(f[i:], '}')
		if end < 0 {
			return nil, errors.New("format: unbalanced \"{\"")
		}
		var n int
		if _, err := fmt.Sscanf(f[i+1:i+end], "%d", &n); err != nil || fmt.Sprint(n) != f[i+1:i+end] || n+1 >= len(a) {
			return nil, fmt.Errorf("format: bad placeholder %q", f[i:i+end+1])
		}
		b.WriteString(ToString(a[n+1]))
		i += end
	}
	return b.String(), nil
}

// join(list, sep=","): a string argument is returned as it is.
func fnJoin(_ *Env, a []any) (any, error) {
	sep := ","
	if len(a) > 1 {
		sep = ToString(a[1])
	}
	l, ok := plain(a[0]).([]any)
	if !ok {
		return ToString(a[0]), nil
	}
	parts := make([]string, len(l))
	for i, x := range l {
		parts[i] = ToString(x)
	}
	return strings.Join(parts, sep), nil
}

func fnToJSON(_ *Env, a []any) (any, error) {
	b, err := json.MarshalIndent(plain(a[0]), "", "  ")
	return string(b), err
}

func fnFromJSON(_ *Env, a []any) (any, error) {
	var v any
	if err := json.Unmarshal([]byte(ToString(a[0])), &v); err != nil {
		return nil, fmt.Errorf("fromJSON: %w", err)
	}
	return v, nil
}

func fnHashFiles(e *Env, a []any) (any, error) {
	if e.HashFiles == nil {
		return nil, errors.New("hashFiles: not available here")
	}
	ps := make([]string, len(a))
	for i, x := range a {
		ps[i] = ToString(x)
	}
	return e.HashFiles(ps)
}
