package config

import (
	"path/filepath"
	"testing"
)

// The hub runner's example configs (examples/hub) and the soak instance's
// (deploy/soak) are valid against the schema an editor checks them with.
// hubrunner's TestExamples loads them and runs the example workflows.
func TestHubExamplesMatchSchema(t *testing.T) {
	files, _ := filepath.Glob("../../../examples/hub/*.yaml")
	if len(files) == 0 {
		t.Fatal("no hub examples")
	}
	s := compileSchema(t)
	for _, f := range append(files, "../../../deploy/soak/config.yaml") {
		if err := s.Validate(yamlToJSONValue(t, f)); err != nil {
			t.Errorf("%s: %v", f, err)
		}
	}
}
