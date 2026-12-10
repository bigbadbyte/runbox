package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

func TestMain_(t *testing.T) {
	var out, errb bytes.Buffer
	if code := realMain([]string{"spec", "schema"}, nil, &out, &errb); code != 0 || !strings.Contains(out.String(), "runbox workflow") {
		t.Fatalf("%d %s %s", code, out.String(), errb.String())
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
