package app

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/sandboxtest"
)

func TestGHAScalesetRunners(t *testing.T) {
	e := &sandboxtest.Engine{}
	e.Put("gha-acme-1a2b3c4d", map[string]string{LabelGHAScalesetManaged: "true"}, true)
	e.Put("gha-acme-00000000", map[string]string{LabelGHAScalesetManaged: "true"}, false) // exited: harmless
	e.Put("sandbox-gha.gha-acme-5e6f7a8b", map[string]string{"io.bbb.sandbox.managed": "true"}, true)
	got, err := GHAScalesetRunners(context.Background(), e)
	if err != nil || len(got) != 1 || got[0] != "gha-acme-1a2b3c4d" {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestCheckSwitchedRefuses(t *testing.T) {
	e := &sandboxtest.Engine{}
	e.Put("gha-acme-2", map[string]string{LabelGHAScalesetManaged: "true"}, true)
	e.Put("gha-acme-1", map[string]string{LabelGHAScalesetManaged: "true"}, true)
	err := CheckSwitched(context.Background(), e)
	if err == nil || !strings.Contains(err.Error(), "gha-acme-1 gha-acme-2") || !strings.Contains(err.Error(), "SWITCH.md") {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckSwitchedClear(t *testing.T) {
	if err := CheckSwitched(context.Background(), &sandboxtest.Engine{}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckSwitchedListError(t *testing.T) {
	boom := errors.New("boom")
	e := &sandboxtest.Engine{Errs: map[string]error{"list": boom}}
	if err := CheckSwitched(context.Background(), e); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}
