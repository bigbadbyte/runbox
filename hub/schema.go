package hub

import (
	"encoding/json"
	"reflect"
	"strings"
)

// Schema returns the JSON Schema (draft 2020-12) of Job v1, generated from
// the Go types. Every property carries x-sandbox-apply: start | live, taken
// from the field's `apply` tag or inherited from the enclosing field.
func Schema() ([]byte, error) {
	root := schemaOf(reflect.TypeOf(Job{}), "")
	root["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	root["$id"] = "https://github.com/bigbadbyte/lib-devops/libs/go/sandbox/hub/job.v1.schema.json"
	root["title"] = KindJob + " " + APIVersion
	props := root["properties"].(map[string]any)
	props["apiVersion"].(map[string]any)["const"] = APIVersion
	props["kind"].(map[string]any)["const"] = KindJob
	props["mode"].(map[string]any)["enum"] = []string{ModeAgent, ModeExec}
	return json.MarshalIndent(root, "", "  ")
}

// schemaOf describes t; apply is the inherited x-sandbox-apply ("" at the root).
func schemaOf(t reflect.Type, apply string) map[string]any {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	s := map[string]any{}
	if apply != "" {
		s["x-sandbox-apply"] = apply
	}
	switch t.Kind() {
	case reflect.Struct:
		s["type"] = "object"
		s["additionalProperties"] = false
		props, required := map[string]any{}, []string{}
		for i := range t.NumField() {
			f := t.Field(i)
			name, omit := jsonName(f)
			if name == "" {
				continue
			}
			props[name] = schemaOf(f.Type, applyOf(f, apply))
			if !omit {
				required = append(required, name)
			}
		}
		s["properties"] = props
		if len(required) > 0 {
			s["required"] = required
		}
	case reflect.Slice:
		s["type"] = "array"
		s["items"] = schemaOf(t.Elem(), apply)
	case reflect.Map:
		s["type"] = "object"
		s["additionalProperties"] = schemaOf(t.Elem(), apply)
	default:
		s["type"] = scalarType(t.Kind())
	}
	return s
}

func applyOf(f reflect.StructField, inherited string) string {
	if a := f.Tag.Get("apply"); a != "" {
		return a
	}
	return inherited
}

func jsonName(f reflect.StructField) (name string, omitempty bool) {
	tag := f.Tag.Get("json")
	if tag == "-" || !f.IsExported() {
		return "", false
	}
	name, opts, _ := strings.Cut(tag, ",")
	if name == "" {
		name = f.Name
	}
	return name, strings.Contains(opts, "omitempty")
}

func scalarType(k reflect.Kind) string {
	switch k {
	case reflect.Bool:
		return "boolean"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	default:
		return "string"
	}
}
