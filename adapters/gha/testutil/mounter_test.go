package testutil

import (
	"errors"
	"slices"
	"testing"
)

func TestFakeMounter(t *testing.T) {
	m := &FakeMounter{Fail: map[string]error{"detach": errors.New("busy")}}
	if err := m.EnsureShared("/s"); err != nil {
		t.Fatal(err)
	}
	if err := m.AttachIDMapped("/a", "/b", 7, true, false); err != nil {
		t.Fatal(err)
	}
	if err := m.Detach("/b"); err == nil {
		t.Fatal("injected failure lost")
	}
	want := []string{"shared /s", "attach /a /b 7 ro=true noexec=false", "detach /b"}
	if got := m.Calls(); !slices.Equal(got, want) {
		t.Fatalf("%q", got)
	}
}
