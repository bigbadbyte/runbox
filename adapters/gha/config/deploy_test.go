package config

import (
	"os"
	"strings"
	"testing"
)

// The shipped deploy example validates and loads (install.sh copies it to
// /etc/sandbox-adapter-gha/config.yaml when there is none).
func TestDeployExampleLoads(t *testing.T) {
	b, err := os.ReadFile("../deploy/config.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	doc := strings.ReplaceAll(string(b), "/etc/sandbox-adapter-gha/app.pem", writeKey(t))
	p := write(t, doc)
	if err := compileSchema(t).Validate(yamlToJSONValue(t, p)); err != nil {
		t.Fatalf("schema: %v", err)
	}
	c := Default()
	if err := LoadFile(c, p); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolveFor(HostCapabilities(), c, nil, nil); err != nil {
		t.Fatalf("loader: %v", err)
	}
}
