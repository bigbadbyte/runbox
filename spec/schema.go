package spec

import (
	"encoding/json"
)

// SchemaTrigger is an optional TriggerKind extension: the JSON Schema of
// the event's configuration. Triggers without it accept any value.
type SchemaTrigger interface {
	Schema() map[string]any
}

// SchemaID is the $id of the workflow schema.
const SchemaID = "https://github.com/bigbadbyte/runbox/spec/workflow.schema.json"

// Schema returns the JSON Schema (draft 2020-12) of a workflow file:
// GitHub Actions keys plus the runbox extensions. Expressions (${{ }}) are
// accepted wherever Parse accepts them. Parse is stricter (cross-key rules,
// expression types); the schema is for editors and tools.
func Schema() []byte {
	s := object(workflowSchema(), "on", "jobs")
	s["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	s["$id"] = SchemaID
	s["title"] = "runbox workflow"
	s["description"] = "GitHub Actions workflow syntax plus runbox extensions (RFC 003)."
	s["$defs"] = defs()
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		panic(err) // only maps, slices, strings and bools: cannot fail
	}
	return append(b, '\n')
}

type schema = map[string]any

func ref(name string) schema { return schema{"$ref": "#/$defs/" + name} }

func desc(s schema, d string) schema {
	out := schema{"description": d}
	for k, v := range s {
		out[k] = v
	}
	return out
}

func object(props schema, required ...string) schema {
	o := schema{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		o["required"] = required
	}
	return o
}

func mapOf(v schema) schema     { return schema{"type": "object", "additionalProperties": v} }
func listOf(v schema) schema    { return schema{"type": "array", "items": v} }
func anyOf(vs ...schema) schema { return schema{"anyOf": vs} }
func enum(vs ...string) schema  { return schema{"enum": vs} }

func ignoredSchema(why string) schema {
	return schema{"description": "Ignored by runbox (a warning; an error in strict mode): " + why}
}

// defs are the shared pieces. A "scalar" is what Parse keeps as text: a
// string, number or boolean (expressions included).
func defs() schema {
	return schema{
		"scalar":       schema{"type": []string{"string", "number", "boolean"}},
		"expr":         schema{"type": "string", "pattern": `^\s*\$\{\{.*\}\}\s*$`, "description": "A ${{ }} expression."},
		"number":       anyOf(schema{"type": "number"}, ref("expr")),
		"bool":         anyOf(schema{"type": "boolean"}, ref("expr")),
		"stringMap":    mapOf(anyOf(ref("scalar"), schema{"type": "null"})),
		"stringOrList": anyOf(ref("scalar"), listOf(ref("scalar"))),
		"defaults": object(schema{"run": object(schema{
			"shell": ref("scalar"), "working-directory": ref("scalar"),
		})}),
		"concurrency": anyOf(ref("scalar"), object(schema{"group": ref("scalar"), "cancel-in-progress": ref("bool")})),
		"container":   anyOf(ref("scalar"), containerSchema()),
		"job":         object(jobSchema()),
		"step":        object(stepSchema()),
		"retry":       retrySchema(),
		"input":       inputSchema(),
	}
}

func workflowSchema() schema {
	return schema{
		"apiVersion":  desc(enum(APIVersion), "Set on runbox-native files; enables strict mode."),
		"kind":        enum("Workflow"),
		"name":        ref("scalar"),
		"run-name":    ref("scalar"),
		"on":          onSchema(),
		"env":         ref("stringMap"),
		"defaults":    ref("defaults"),
		"concurrency": ref("concurrency"),
		"permissions": ignoredSchema(whyPermissions),
		"jobs": schema{
			"type": "object", "minProperties": 1, "additionalProperties": ref("job"),
			"propertyNames": schema{"pattern": idRe.String()},
		},
	}
}

// onSchema: an event, a list of events or a mapping; registered triggers
// that describe themselves (SchemaTrigger) get their schema, other events
// accept anything (Parse warns that runbox never fires them).
func onSchema() schema {
	props := schema{}
	for _, t := range triggers.all() {
		if s, ok := t.(SchemaTrigger); ok {
			props[t.Event()] = anyOf(schema{"type": "null"}, s.Schema())
		}
	}
	return anyOf(
		schema{"type": "string"},
		listOf(schema{"type": "string"}),
		schema{"type": "object", "properties": props},
	)
}
