package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// The hub runner and the SQLite store are linked in.
func TestMain_(t *testing.T) {
	var out, errb bytes.Buffer
	code := realMain([]string{"run", "-runner", "hub", "-h"}, nil, &out, &errb)
	if code != 0 || !strings.Contains(errb.String(), "hub") {
		t.Fatalf("%d %s", code, errb.String())
	}
	errb.Reset()
	if code := realMain([]string{"server", "start", "-h"}, nil, &out, &errb); code != 0 || !strings.Contains(errb.String(), "sqlite") {
		t.Fatalf("%d %s", code, errb.String())
	}
	var got int
	exit = func(c int) { got = c }
	defer func() { exit = os.Exit }()
	os.Args = []string{"runbox", "nope"}
	stderr := os.Stderr
	os.Stderr, _ = os.Open(os.DevNull)
	defer func() { os.Stderr = stderr }()
	main()
	if got != 2 {
		t.Fatal(got)
	}
}
