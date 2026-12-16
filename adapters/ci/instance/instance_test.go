package instance

import (
	"reflect"
	"strings"
	"testing"
)

// want compares named fields of got with their expected values.
func want(t *testing.T, got Instance, fields map[string]any) {
	t.Helper()
	v := reflect.ValueOf(got)
	for name, exp := range fields {
		if f := v.FieldByName(name).Interface(); !reflect.DeepEqual(f, exp) {
			t.Errorf("%s = %v, want %v", name, f, exp)
		}
	}
}

// Default must stay gha-scaleset's names byte for byte (RFC 002).
func TestDefaultIsGHAScaleset(t *testing.T) {
	want(t, Default, map[string]any{
		"Name": "", "EnginePrefix": "", "KeepPrefix": "gha-sticky", "SliceBase": "gha", "HostUnitPrefix": "gha-host-runner-",
		"HostDir": "/var/lib/gha-host-runners", "StageDir": "/run/sandbox-adapter-gha/stage",
		"StateDir": "/var/lib/sandbox-adapter-gha", "RunDir": "/run/sandbox-adapter-gha", "Chain": "GHA-CI", "Network": "gha-ci",
		"NetLabel": "io.bbb.gha-scaleset.managed", "DNSControl": "/run/gha-dns/control.sock", "CacheControl": "/run/gha-registry-cache/control.sock",
		"CacheDir": "/srv/gha/registry-cache", "SwitchGuard": true,
	})
	if l := Default.UsernsBlock.Line(); l != "gha-host-runners:1879048192:4194304" {
		t.Fatal(l)
	}
	if got, err := Named(""); err != nil || !reflect.DeepEqual(got, Default) {
		t.Fatal(got, err)
	}
}

// A named instance shares no name with Default.
func TestNamedSharesNothing(t *testing.T) {
	n, err := Named("rbxdev")
	if err != nil {
		t.Fatal(err)
	}
	want(t, n, map[string]any{"Name": "rbxdev", "EnginePrefix": "rbxdev-", "Chain": "RBXDEV-CI", "Network": "rbxdev-ci",
		"NetLabel": "io.bbb.rbxdev.managed", "SwitchGuard": false})
	if l := n.UsernsBlock.Line(); l != "rbxdev-host-runners:1912602624:1048576" {
		t.Fatal(l)
	}
	if err := n.UsernsBlock.Validate(); err != nil {
		t.Fatal(err)
	}
	dv, nv := reflect.ValueOf(Default), reflect.ValueOf(n)
	for i := 0; i < dv.NumField(); i++ {
		s, _ := nv.Field(i).Interface().(string)
		if s != "" && (s == dv.Field(i).Interface() || strings.Contains(strings.ToLower(s), "gha")) {
			t.Errorf("%s = %q overlaps the default", dv.Type().Field(i).Name, s)
		}
	}
}

// The named block lies after gha-scaleset's and wisp's blocks.
func TestNamedBlockClear(t *testing.T) {
	d := Default.UsernsBlock
	if uint64(NamedBlock.Base) < uint64(d.Base)+uint64(d.Size)*uint64(d.Slots) || NamedBlock.Base < 0x71000000+64*65536 {
		t.Fatal("named block overlaps gha-scaleset's or wisp's")
	}
}

func TestNamedRefuses(t *testing.T) {
	for _, bad := range []string{"Dev", "1dev", "dev-1", "dev_1", "averyverylongname", "gha", "runbox", "rbx", "sandbox", "default"} {
		if _, err := Named(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// Runbox1 must stay runbox 1.0's names byte for byte (RFC 012).
func TestRunbox1IsRunbox10(t *testing.T) {
	got, err := Named(Runbox1Name)
	if err != nil || !reflect.DeepEqual(got, Runbox1) {
		t.Fatal(got, err)
	}
	want(t, got, map[string]any{
		"Name": "runbox1", "KeepPrefix": "runbox-sticky", "SliceBase": "runbox", "HostUnitPrefix": "runbox-host-runner-",
		"HostDir": "/var/lib/runbox-host-runners", "StateDir": "/var/lib/runbox", "RunDir": "/run/runbox", "Chain": "RUNBOX",
		"Network": "runbox", "NetLabel": "io.github.bigbadbyte.runbox.managed", "DNSControl": "/run/runbox-dns/control.sock",
		"CacheControl": "/run/runbox-registry-cache/control.sock", "CacheDir": "/srv/runbox/registry-cache",
		"MetricNS": "runbox", "NamePrefix": "rbx-", "SwitchGuard": true,
	})
	if l := got.UsernsBlock.Line(); l != "runbox-host-runners:1879048192:4194304" {
		t.Fatal(l)
	}
}
