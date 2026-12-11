package api

import (
	"reflect"
	"strconv"
	"strings"
	"time"
)

// OpenAPI is the API's OpenAPI 3.1 document, made from the route table;
// testdata/openapi.json is its golden copy.
func OpenAPI() map[string]any {
	paths := map[string]any{}
	schemas := map[string]any{"Error": schemaOf(reflect.TypeOf(Error{}), nil)}
	for _, rt := range routes {
		item, _ := paths[rt.Path].(map[string]any)
		if item == nil {
			item = map[string]any{}
			paths[rt.Path] = item
		}
		item[strings.ToLower(rt.Method)] = operation(rt, schemas)
	}
	return map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": "runbox control plane", "version": "v1"},
		"paths":   paths,
		"components": map[string]any{
			"schemas":         schemas,
			"securitySchemes": map[string]any{"token": map[string]any{"type": "http", "scheme": "bearer"}},
		},
		"security": []any{map[string]any{"token": []any{}}},
	}
}

func operation(rt route, schemas map[string]any) map[string]any {
	errRef := map[string]any{"description": "error", "content": jsonOf(ref("Error"))}
	op := map[string]any{
		"summary":   rt.Summary,
		"responses": map[string]any{strconv.Itoa(rt.Status): map[string]any{"description": "ok", "content": contentOf(rt, schemas)}, "default": errRef},
	}
	if rt.Public {
		op["security"] = []any{} // authenticated by the handler (a signature)
	} else {
		op["x-scope"] = string(rt.Scope)
	}
	var params []any
	for _, seg := range strings.Split(rt.Path, "/") {
		if strings.HasPrefix(seg, "{") {
			params = append(params, param(strings.Trim(seg, "{}"), "path", true))
		}
	}
	for _, q := range rt.Query {
		params = append(params, param(q, "query", false))
	}
	if params != nil {
		op["parameters"] = params
	}
	switch {
	case rt.Upload:
		op["requestBody"] = map[string]any{"required": true, "content": bytesOf()}
	case rt.Request != nil:
		op["requestBody"] = map[string]any{"required": true, "content": jsonOf(named(rt.Request, schemas))}
	}
	return op
}

func param(name, in string, required bool) map[string]any {
	return map[string]any{"name": name, "in": in, "required": required, "schema": map[string]any{"type": "string"}}
}

// contentOf is the success reply: JSON, or a stream of events each holding
// one JSON value.
func contentOf(rt route, schemas map[string]any) map[string]any {
	if rt.Download {
		return bytesOf()
	}
	if rt.Stream {
		// OpenAPI 3.1 can't type stream items (3.2's itemSchema): an extension says it.
		return map[string]any{"text/event-stream": map[string]any{"schema": map[string]any{"type": "string"},
			"x-item-schema": named(rt.Response, schemas)}}
	}
	return jsonOf(named(rt.Response, schemas))
}

func jsonOf(schema any) map[string]any {
	return map[string]any{"application/json": map[string]any{"schema": schema}}
}

func bytesOf() map[string]any {
	return map[string]any{"application/octet-stream": map[string]any{"schema": map[string]any{"type": "string", "format": "binary"}}}
}

func ref(name string) map[string]any { return map[string]any{"$ref": "#/components/schemas/" + name} }

// named adds v's type to schemas and returns a reference to it.
func named(v any, schemas map[string]any) map[string]any {
	t := reflect.TypeOf(v)
	schemas[t.Name()] = schemaOf(t, schemas)
	return ref(t.Name())
}

var timeType = reflect.TypeOf(time.Time{})

// schemaOf is the JSON schema of a Go type as encoding/json writes it;
// named structs other than the top one become references.
func schemaOf(t reflect.Type, schemas map[string]any) map[string]any {
	switch {
	case t == timeType:
		return map[string]any{"type": "string", "format": "date-time"}
	case t.Kind() == reflect.Pointer:
		return schemaOf(t.Elem(), schemas)
	case t.Kind() == reflect.Struct:
		return structSchema(t, schemas)
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return map[string]any{} // json.RawMessage: any JSON
	case t.Kind() == reflect.Slice:
		return map[string]any{"type": "array", "items": schemaOf(t.Elem(), schemas)}
	case t.Kind() == reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": schemaOf(t.Elem(), schemas)}
	}
	if k, ok := kinds[t.Kind()]; ok {
		return map[string]any{"type": k}
	}
	return map[string]any{} // any JSON value
}

// kinds are the JSON types of scalar Go kinds.
var kinds = map[reflect.Kind]string{reflect.String: "string", reflect.Bool: "boolean", reflect.Int: "integer",
	reflect.Int64: "integer", reflect.Float64: "number"}

func structSchema(t reflect.Type, schemas map[string]any) map[string]any {
	props := map[string]any{}
	var required []any
	for i := range t.NumField() {
		f := t.Field(i)
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		if !f.IsExported() || name == "-" {
			continue
		}
		props[name] = fieldSchema(f.Type, schemas)
		if !strings.Contains(opts, "omitempty") && f.Type.Kind() != reflect.Pointer {
			required = append(required, name)
		}
	}
	out := map[string]any{"type": "object", "properties": props}
	if required != nil {
		out["required"] = required
	}
	return out
}

// fieldSchema references named API structs (adding them to schemas).
func fieldSchema(t reflect.Type, schemas map[string]any) map[string]any {
	el := t
	if el.Kind() == reflect.Slice {
		el = el.Elem()
	}
	if el.Kind() != reflect.Struct || el == timeType || schemas == nil {
		return schemaOf(t, schemas)
	}
	schemas[el.Name()] = schemaOf(el, schemas)
	if el == t {
		return ref(el.Name())
	}
	return map[string]any{"type": "array", "items": ref(el.Name())}
}
