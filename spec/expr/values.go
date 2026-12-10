package expr

import (
	"encoding/json"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"
)

// Values are JSON shapes: nil, bool, float64, string, []any and
// map[string]any. Normalize converts other Go values to them.

// Kind is a value's (or a static type's) kind.
type Kind uint8

// Kinds. KAny is only a static type: "not known before run time".
const (
	KAny Kind = iota
	KNull
	KBool
	KNumber
	KString
	KArray
	KObject
)

var kindNames = [...]string{"any", "null", "boolean", "number", "string", "list", "object"}

func (k Kind) String() string { return kindNames[k] }

// filtered is the result of an object filter (x.*): indexing it indexes
// every element.
type filtered []any

func kindOf(v any) Kind {
	switch v.(type) {
	case nil:
		return KNull
	case bool:
		return KBool
	case float64:
		return KNumber
	case string:
		return KString
	case []any, filtered:
		return KArray
	}
	return KObject
}

// Normalize returns v as a JSON-shaped value (round trip through JSON).
func Normalize(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(b, &out)
	return out, err
}

// Truthy: false, 0, -0, NaN, "" and null are false; everything else true.
func Truthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case bool:
		return v
	case float64:
		return v != 0 && !math.IsNaN(v)
	case string:
		return v != ""
	}
	return true
}

// ToNumber coerces as GitHub does: null 0, booleans 1/0, strings parsed
// ("" is 0, junk NaN), lists and objects NaN.
func ToNumber(v any) float64 {
	switch v := v.(type) {
	case nil:
		return 0
	case bool:
		if v {
			return 1
		}
		return 0
	case float64:
		return v
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if f, ok := parseNumber(s); ok {
			return f
		}
	}
	return math.NaN()
}

// ToString coerces as GitHub does (lists "Array", objects "Object").
func ToString(v any) string {
	switch v := v.(type) {
	case nil:
		return ""
	case bool:
		return strconv.FormatBool(v)
	case float64:
		return formatNumber(v)
	case string:
		return v
	case []any, filtered:
		return "Array"
	}
	return "Object"
}

func formatNumber(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	case f == 0:
		return "0"
	}
	return strconv.FormatFloat(f, 'f', -1, 64)
}

// Equal is GitHub's ==: strings case-insensitive, other kinds compared as
// numbers, lists and objects only equal to themselves.
func Equal(a, b any) bool {
	ka, kb := kindOf(a), kindOf(b)
	if ka >= KArray || kb >= KArray {
		return ka == kb && sameRef(a, b)
	}
	if ka == KString && kb == KString {
		return strings.EqualFold(a.(string), b.(string))
	}
	if ka == KNull && kb == KNull {
		return true
	}
	return ToNumber(a) == ToNumber(b)
}

// sameRef: the same list or object (GitHub compares them by reference).
// Empty lists have no identity here and are never equal.
func sameRef(a, b any) bool {
	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	return va.Kind() == vb.Kind() && va.Len() == vb.Len() && va.Len() > 0 && va.Pointer() == vb.Pointer()
}

// compare is <, <=, > and >=: strings case-insensitive, others as numbers
// (NaN, lists and objects: false).
func compare(op Op, a, b any) bool {
	ka, kb := kindOf(a), kindOf(b)
	if ka >= KArray || kb >= KArray {
		return false
	}
	var c int
	if ka == KString && kb == KString {
		c = strings.Compare(strings.ToUpper(a.(string)), strings.ToUpper(b.(string)))
	} else {
		x, y := ToNumber(a), ToNumber(b)
		if math.IsNaN(x) || math.IsNaN(y) {
			return false
		}
		c = cmpFloat(x, y)
	}
	switch op {
	case OpLt:
		return c < 0
	case OpLe:
		return c <= 0
	case OpGt:
		return c > 0
	}
	return c >= 0
}

func cmpFloat(x, y float64) int {
	switch {
	case x < y:
		return -1
	case x > y:
		return 1
	}
	return 0
}

// index is x[key]: object keys case-insensitive, list indexes integral;
// anything else null. On a filtered list it indexes every element.
func index(x, key any) any {
	switch v := x.(type) {
	case filtered:
		out := filtered{}
		for _, e := range v {
			if r := index(e, key); r != nil {
				out = append(out, r)
			}
		}
		return out
	case map[string]any:
		return lookup(v, ToString(key))
	case []any:
		n := ToNumber(key)
		if i := int(n); float64(i) == n && i >= 0 && i < len(v) {
			return v[i]
		}
	}
	return nil
}

func lookup(m map[string]any, k string) any {
	if v, ok := m[k]; ok {
		return v
	}
	for _, kk := range sortedKeys(m) {
		if strings.EqualFold(kk, k) {
			return m[kk]
		}
	}
	return nil
}

func sortedKeys[T any](m map[string]T) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// star is x.*: a list's elements or an object's values (in key order; GitHub
// keeps document order). On a filtered list it flattens one level.
func star(x any) filtered {
	out := filtered{}
	switch v := x.(type) {
	case filtered:
		for _, e := range v {
			out = append(out, star(e)...)
		}
	case []any:
		out = append(out, v...)
	case map[string]any:
		for _, k := range sortedKeys(v) {
			out = append(out, v[k])
		}
	}
	return out
}

// plain turns a filtered list into a plain one.
func plain(v any) any {
	if f, ok := v.(filtered); ok {
		return []any(f)
	}
	return v
}
