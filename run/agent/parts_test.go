package agent

import (
	"bytes"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/spec"
)

func mustParse(t *testing.T, src string) *spec.Workflow {
	t.Helper()
	w, ds := spec.Parse("w.yml", []byte(src))
	if ds.HasErrors() {
		t.Fatalf("%s", ds)
	}
	return w
}

func TestMasker(t *testing.T) {
	m := NewMasker("hunter22", "ab", "line one\nline two\r\n")
	m.Add("hunter22-long")
	enc := base64.StdEncoding.EncodeToString([]byte("xxhunter22yy"))
	for in, want := range map[string]string{
		"pw hunter22-long and hunter22": "pw *** and ***",
		"ab stays":                      "ab stays",
		"got line two":                  "got ***",
		"b64 " + base64.StdEncoding.EncodeToString([]byte("hunter22")): "b64 ***",
	} {
		if got := m.Apply(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
	if got := m.Apply(enc); got == enc {
		t.Errorf("embedded base64 not masked: %s", enc)
	}
}

func TestProtocol(t *testing.T) {
	var buf bytes.Buffer
	s := NewJSONSink(&buf)
	for _, e := range []Event{{Type: EvHello, Protocol: Protocol}, {Type: EvLog, Step: 1, Text: "x"}} {
		if err := s.Send(e); err != nil {
			t.Fatal(err)
		}
	}
	var got []Event
	if err := Decode(bytes.NewReader(buf.Bytes()), func(e Event) error { got = append(got, e); return nil }); err != nil || len(got) != 2 || got[1].Text != "x" {
		t.Fatal(got, err)
	}
	if err := Decode(strings.NewReader(`{"type":"log"}`), func(Event) error { return nil }); err == nil {
		t.Fatal("want hello first")
	}
	if err := Decode(strings.NewReader(`{`), func(Event) error { return nil }); err == nil {
		t.Fatal("want decode error")
	}
	stop := errors.New("stop")
	if err := Decode(bytes.NewReader(buf.Bytes()), func(Event) error { return stop }); err != stop {
		t.Fatal(err)
	}
	if err := NewJSONSink(failWriter{}).Send(Event{Type: EvLog}); err == nil {
		t.Fatal("want write error")
	}
	var n int
	if SinkFunc(func(Event) error { n++; return nil }).Send(Event{}); n != 1 {
		t.Fatal(n)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

func TestParseKeyValues(t *testing.T) {
	kv, err := ParseKeyValues("a=1\r\n\nb=x=y\nc<<E\n1\n2\nE\nd<<E=\nv\nE=\n")
	if err != nil || kv["a"] != "1" || kv["b"] != "x=y" || kv["c"] != "1\n2" || kv["d"] != "v" {
		t.Fatal(kv, err)
	}
	for _, bad := range []string{"novalue", "c<<\nx\n", "c<<E\nx\n"} {
		if _, err := ParseKeyValues(bad); err == nil {
			t.Error(bad)
		}
	}
	if p := ParsePath(" /a \n\n/b\n"); len(p) != 2 || p[0] != "/a" {
		t.Fatal(p)
	}
}

func TestShells(t *testing.T) {
	RegisterShell("test-zsh", Shell{Args: []string{"zsh", "{0}"}, Ext: ".zsh"})
	if s, err := shellFor("test-zsh"); err != nil || s.args("/f")[1] != "/f" {
		t.Fatal(s, err)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("want panic")
		}
	}()
	RegisterShell("bash", Shell{})
}

func TestStepNames(t *testing.T) {
	j := &jobRun{req: Request{Workflow: &spec.Workflow{}, Job: &spec.Job{}}, masker: NewMasker()}
	bad := mustParse(t, "on: push\njobs:\n  a:\n    runs-on: x\n    steps: [{name: \"n ${{ fromJSON('{') }}\", run: x}]\n")
	for s, want := range map[*spec.Step]string{
		{Uses: &spec.String{Value: "o/r@v"}}: "Run o/r@v",
		{}:                                   "step",
		{Run: &spec.String{Value: "\n echo a\n b\n"}}: "Run echo a",
		bad.Jobs[0].Steps[0]:                          "n ${{ fromJSON('{') }}",
	} {
		if got := newFrame(j).stepName(s); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	if jobStatus("failure") != "failure" || runnerArch() == "" {
		t.Fatal("helpers")
	}
}

func TestMarkAttempt(t *testing.T) {
	if e := MarkAttempt(Event{Type: EvLog}, 1); e.JobAttempt != 0 {
		t.Fatal("first attempt marked", e)
	}
	if e := MarkAttempt(Event{Type: EvLog}, 3); e.JobAttempt != 3 {
		t.Fatal(e)
	}
}
