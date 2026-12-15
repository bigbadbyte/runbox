package spec

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// miniSchema checks a value against the subset of JSON Schema that Schema
// uses ($ref, anyOf, type, enum, properties, additionalProperties,
// propertyNames, required, items, min/max, pattern, minLength,
// minProperties, minItems). It returns the first problem, or "".
type miniSchema struct{ defs map[string]any }

func (m miniSchema) check(s map[string]any, v any, at string) string {
	if r, ok := s["$ref"].(string); ok {
		return m.check(m.defs[strings.TrimPrefix(r, "#/$defs/")].(map[string]any), v, at)
	}
	if alts, ok := s["anyOf"].([]any); ok {
		return m.anyOf(alts, v, at)
	}
	if e, ok := s["enum"].([]any); ok && !inEnum(e, v) {
		return fmt.Sprintf("%s: %v not in %v", at, v, e)
	}
	if t, ok := s["type"]; ok && !hasType(t, v) {
		return fmt.Sprintf("%s: %T is not %v", at, v, t)
	}
	switch x := v.(type) {
	case map[string]any:
		return m.object(s, x, at)
	case []any:
		return m.array(s, x, at)
	case string:
		return m.str(s, x, at)
	case float64:
		return num(s, x, at)
	}
	return ""
}

func (m miniSchema) anyOf(alts []any, v any, at string) string {
	var errs []string
	for _, a := range alts {
		e := m.check(a.(map[string]any), v, at)
		if e == "" {
			return ""
		}
		errs = append(errs, e)
	}
	return strings.Join(errs, " | ")
}

func inEnum(e []any, v any) bool {
	for _, x := range e {
		if x == v {
			return true
		}
	}
	return false
}

func hasType(t, v any) bool {
	if ts, ok := t.([]any); ok {
		for _, x := range ts {
			if hasType(x, v) {
				return true
			}
		}
		return false
	}
	switch x := v.(type) {
	case map[string]any:
		return t == "object"
	case []any:
		return t == "array"
	case string:
		return t == "string"
	case bool:
		return t == "boolean"
	case float64:
		return t == "number" || t == "integer" && x == float64(int64(x))
	}
	return t == "null"
}

func (m miniSchema) object(s, x map[string]any, at string) string {
	props, _ := s["properties"].(map[string]any)
	for _, r := range asList(s["required"]) {
		if _, ok := x[r.(string)]; !ok {
			return fmt.Sprintf("%s: needs %s", at, r)
		}
	}
	if n, ok := s["minProperties"].(float64); ok && float64(len(x)) < n {
		return at + ": too few properties"
	}
	for k, v := range x {
		if pn, ok := s["propertyNames"].(map[string]any); ok {
			if e := m.check(pn, k, at+"."+k); e != "" {
				return e
			}
		}
		sub, ok := props[k].(map[string]any)
		if !ok {
			sub, ok = s["additionalProperties"].(map[string]any)
		}
		if !ok {
			if s["additionalProperties"] == false {
				return fmt.Sprintf("%s: unknown key %q", at, k)
			}
			continue
		}
		if e := m.check(sub, v, at+"."+k); e != "" {
			return e
		}
	}
	return ""
}

func asList(v any) []any { l, _ := v.([]any); return l }

func (m miniSchema) array(s map[string]any, x []any, at string) string {
	if n, ok := s["minItems"].(float64); ok && float64(len(x)) < n {
		return at + ": too few items"
	}
	items, ok := s["items"].(map[string]any)
	for i, v := range x {
		if !ok {
			break
		}
		if e := m.check(items, v, fmt.Sprintf("%s[%d]", at, i)); e != "" {
			return e
		}
	}
	return ""
}

func (m miniSchema) str(s map[string]any, x, at string) string {
	if n, ok := s["minLength"].(float64); ok && float64(len(x)) < n {
		return at + ": too short"
	}
	if p, ok := s["pattern"].(string); ok && !regexp.MustCompile(p).MatchString(x) {
		return fmt.Sprintf("%s: %q does not match %s", at, x, p)
	}
	return ""
}

func num(s map[string]any, x float64, at string) string {
	if n, ok := s["minimum"].(float64); ok && x < n {
		return fmt.Sprintf("%s: %v < %v", at, x, n)
	}
	if n, ok := s["maximum"].(float64); ok && x > n {
		return fmt.Sprintf("%s: %v > %v", at, x, n)
	}
	if n, ok := s["exclusiveMinimum"].(float64); ok && x <= n {
		return fmt.Sprintf("%s: %v <= %v", at, x, n)
	}
	return ""
}

// loadSchema returns the schema as plain JSON values plus a checker.
func loadSchema(t *testing.T) (map[string]any, miniSchema) {
	t.Helper()
	var s map[string]any
	if err := json.Unmarshal(Schema(), &s); err != nil {
		t.Fatal(err)
	}
	return s, miniSchema{defs: s["$defs"].(map[string]any)}
}

// yamlJSON reads YAML as JSON-shaped values (numbers as float64).
func yamlJSON(t *testing.T, src string) any {
	t.Helper()
	var v any
	if err := yaml.Unmarshal([]byte(src), &v); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSchemaGolden(t *testing.T) {
	golden(t, "testdata/workflow.schema.json", string(Schema()))
}

// The corpus and the runbox examples are valid against the schema.
func TestSchemaAcceptsCorpus(t *testing.T) {
	s, m := loadSchema(t)
	files, _ := filepath.Glob("testdata/gha/*/*.y*ml")
	// the soak suite (RFC 011) and the examples: runbox extensions in use
	soak, _ := filepath.Glob("../testdata/soak/*.yml")
	ex, _ := filepath.Glob("../examples/workflows/*.yml")
	if len(soak) == 0 || len(ex) == 0 {
		t.Fatal("no soak suite or examples")
	}
	for _, f := range slices.Concat(files, soak, ex) {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if e := m.check(s, yamlJSON(t, string(src)), f); e != "" {
			t.Errorf("%s", e)
		}
	}
	for _, src := range []string{minimal, withJob(allExtensions), withStep("retry: {attempts: 2, on: 1}"),
		"apiVersion: runbox/v1\nkind: Workflow\n" + withOn("on: {schedule: [{cron: '* * * * *'}], workflow_dispatch: {inputs: {x: {type: list}}}}")} {
		if e := m.check(s, yamlJSON(t, src), "src"); e != "" {
			t.Errorf("%s\n%s", e, src)
		}
	}
}

// Every runbox extension has a schema entry that rejects a bad value.
func TestSchemaRejectsBadExtensions(t *testing.T) {
	s, m := loadSchema(t)
	for name, src := range map[string]string{
		"resources": withJob("resources: {cpus: 0}"),
		"res key":   withJob("resources: {gpus: 1}"),
		"preset":    withJob("sandbox: {preset: paranoid}"),
		"volume":    withJob("volumes: [{path: /x}]"),
		"cache":     withJob("caches: [{key: k}]"),
		"retry":     withJob("retry: {attempts: 0}"),
		"retry on":  withJob("retry: {on: [300]}"),
		"secrets":   withJob("secrets: [[a]]"),
		"queue":     withJob("queue: {maxWaiting: -1}"),
		"step key":  withStep("retries: 1"),
		"job id":    strings.Replace(minimal, "  a:", "  1a:", 1),
		"version":   "apiVersion: v2\n" + minimal,
		"cron":      withOn("on: {schedule: [{at: x}]}"),
		"push":      withOn("on: {push: {branch: x}}"),
		"no jobs":   "on: push\n",
	} {
		if m.check(s, yamlJSON(t, src), "src") == "" {
			t.Errorf("%s: schema accepts\n%s", name, src)
		}
	}
}
