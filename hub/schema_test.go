package hub

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

const schemaGolden = "testdata/job.v1.schema.json"

// The Job v1 schema is a versioned interface: any change shows up here.
// Regenerate with: go test ./hub -run TestSchemaGolden -update
func TestSchemaGolden(t *testing.T) {
	got, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *update {
		if err := os.MkdirAll(filepath.Dir(schemaGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(schemaGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(schemaGolden)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(got) != string(want) {
		t.Fatalf("schema changed; review and run with -update.\ngot:\n%s", got)
	}
}

// Every property, at every depth, says when it applies.
func TestSchemaEveryFieldHasApply(t *testing.T) {
	raw, err := Schema()
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		t.Fatal(err)
	}
	var walk func(path string, s map[string]any)
	n := 0
	walk = func(path string, s map[string]any) {
		props, _ := s["properties"].(map[string]any)
		for name, p := range props {
			ps := p.(map[string]any)
			a := ps["x-sandbox-apply"]
			if a != "start" && a != "live" {
				t.Errorf("%s.%s: x-sandbox-apply = %v", path, name, a)
			}
			n++
			walk(path+"."+name, ps)
			if items, ok := ps["items"].(map[string]any); ok {
				walk(path+"."+name+"[]", items)
			}
		}
	}
	walk("$", root)
	if n < 30 {
		t.Fatalf("only %d properties walked", n)
	}
	props := root["properties"].(map[string]any)
	if props["live"].(map[string]any)["x-sandbox-apply"] != "live" || props["start"].(map[string]any)["x-sandbox-apply"] != "start" {
		t.Fatal("start/live parts mislabelled")
	}
}

func TestScalarTypes(t *testing.T) {
	type all struct {
		B bool    `json:"b"`
		U uint8   `json:"u"`
		F float32 `json:"f"`
		S string  `json:"-"`
		x int
	}
	_ = all{x: 0}
	s := schemaOf(reflect.TypeOf(all{}), "start")
	props := s["properties"].(map[string]any)
	if len(props) != 3 || props["b"].(map[string]any)["type"] != "boolean" || props["u"].(map[string]any)["type"] != "integer" ||
		props["f"].(map[string]any)["type"] != "number" {
		t.Fatalf("props: %v", props)
	}
}
