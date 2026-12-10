package config

import (
	"slices"
	"testing"
)

func TestKeys(t *testing.T) {
	var keys []string
	byKey := map[string]KeyInfo{}
	for _, k := range Keys() {
		keys = append(keys, k.Key)
		byKey[k.Key] = k
	}
	if len(keys) != len(options) || !byKey["token"].Secret || !byKey["config.src.type"].CLIOnly || !byKey["metrics.listen"].RootOnly {
		t.Fatalf("%+v", byKey)
	}
	if byKey["maxRunners"].RootOnly || byKey["maxRunners"].Secret || byKey["maxRunners"].CLIOnly {
		t.Fatal("maxRunners attributes")
	}
	f := VolumeFields()
	if !slices.Equal(f, volumeFields) {
		t.Fatal(f)
	}
	f[0] = "x"
	if volumeFields[0] == "x" {
		t.Fatal("VolumeFields must return a copy")
	}
}
