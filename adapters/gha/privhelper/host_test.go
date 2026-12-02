package privhelper

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/bigbadbyte/runbox/hostrun"
	"github.com/bigbadbyte/runbox/hostrun/rootplan"
)

const (
	hostSB   = "sandbox-gha." + runner
	hostUnit = "gha-host-runner-0123456789ab"
	imgID    = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	stickyK  = "gha.default_set"
)

var hostPol = Policy{NamePrefix: []string{"gha-"}, Host: &HostPolicy{Prefix: []string{"sandbox-gha."}, UnitPrefix: "gha-host-runner-",
	Slices: map[string]bool{"": true, "gha-p.slice": true}, Sticky: []string{stickyK}}}

func hostReq(op Op, h HostRequest) Request { return Request{Op: op, HostRequest: h} }

var specJSON = json.RawMessage(`{"Root":"/r","Hostname":"h","Binds":null,"Env":null,"Argv":["/init"]}`)

func TestValidateHost(t *testing.T) {
	prep := HostRequest{Sandbox: hostSB, ImageID: imgID, Holder: "abcdef0123456789", Hostname: runner, Spec: specJSON}
	ok := []Request{
		hostReq(OpUnpackImage, HostRequest{ImageID: imgID}),
		hostReq(OpPrepareRoot, prep),
		hostReq(OpPrepareRoot, withSticky(prep, stickyK)),
		hostReq(OpMakeDirs, HostRequest{Sandbox: hostSB}),
		hostReq(OpCleanupRoot, HostRequest{Sandbox: hostSB}),
		hostReq(OpNetPid, HostRequest{Sandbox: hostSB}),
		hostReq(OpStickyReset, HostRequest{Sticky: stickyK}),
		hostReq(OpReadFile, HostRequest{Sandbox: hostSB, Path: "/etc/os-release"}),
		hostReq(OpStopUnit, HostRequest{Unit: hostUnit}),
		hostReq(OpUnitActive, HostRequest{Unit: hostUnit}),
		hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: hostUnit, Slice: "gha-p.slice", NetPid: 42, Limits: &hostrun.UnitLimits{Pids: 9}}),
		hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: hostUnit, NetPid: 42}),
	}
	for _, r := range ok {
		if err := hostPol.Validate(r); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	for i, r := range badHost(prep) {
		if err := hostPol.Validate(r); err == nil {
			t.Fatalf("%d: accepted %+v", i, r)
		}
	}
	if err := pol.Validate(hostReq(OpMakeDirs, HostRequest{Sandbox: hostSB})); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatal(err)
	}
	if err := hostPol.Validate(Request{Op: "host.other"}); err == nil {
		t.Fatal("unknown host op")
	}
}

func withSticky(h HostRequest, k string) HostRequest { h.Sticky = k; return h }

func badHost(prep HostRequest) []Request {
	other := prep
	other.Hostname = "gha-ffffffff"
	noSpec := prep
	noSpec.Spec = nil
	badHolder := prep
	badHolder.Holder = "../x"
	return []Request{
		hostReq(OpUnpackImage, HostRequest{ImageID: "sha256:" + imgID}),
		hostReq(OpPrepareRoot, other),
		hostReq(OpPrepareRoot, noSpec),
		hostReq(OpPrepareRoot, badHolder),
		hostReq(OpPrepareRoot, withSticky(prep, "other")),
		hostReq(OpPrepareRoot, HostRequest{Sandbox: "x"}),
		hostReq(OpMakeDirs, HostRequest{Sandbox: runner}),
		hostReq(OpMakeDirs, HostRequest{Sandbox: "sandbox-gha.../etc"}),
		hostReq(OpCleanupRoot, HostRequest{Sandbox: "sandbox-gha.other-0123abcd"}),
		hostReq(OpStickyReset, HostRequest{Sticky: "other"}),
		hostReq(OpReadFile, HostRequest{Sandbox: hostSB, Path: "etc/x"}),
		hostReq(OpReadFile, HostRequest{Sandbox: hostSB, Path: "/"}),
		hostReq(OpReadFile, HostRequest{Sandbox: hostSB, Path: "/a/../b"}),
		hostReq(OpReadFile, HostRequest{Path: "/a"}),
		hostReq(OpStopUnit, HostRequest{Unit: "gha-host-runner-0123"}),
		hostReq(OpUnitActive, HostRequest{Unit: "ssh"}),
		hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: hostUnit, Slice: "user.slice", NetPid: 42}),
		hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: hostUnit, NetPid: 1}),
		hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: "x", NetPid: 42}),
		hostReq(OpStartUnit, HostRequest{Unit: hostUnit, NetPid: 42}),
		hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: hostUnit, NetPid: 42, Limits: &hostrun.UnitLimits{Pids: -1}}),
	}
}

func TestValidateHostEmptyPrefixes(t *testing.T) {
	p := Policy{NamePrefix: []string{"gha-"}, Host: &HostPolicy{}}
	if p.Validate(hostReq(OpMakeDirs, HostRequest{Sandbox: runner})) == nil || p.Validate(hostReq(OpStopUnit, HostRequest{Unit: "0123456789ab"})) == nil {
		t.Fatal("empty prefixes accept")
	}
}

// fakeRoot records calls; err fails every one.
type fakeRoot struct {
	mu     sync.Mutex // the race detector can't see the socket's ordering
	calls  []string
	err    error
	data   []byte
	stream string
	prep   hostrun.Prepare
	unit   hostrun.UnitRequest
}

func (f *fakeRoot) rec(s string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
	return f.err
}

// rootState is a copy of what the fake saw.
type rootState struct {
	calls  []string
	stream string
	prep   hostrun.Prepare
	unit   hostrun.UnitRequest
}

func (f *fakeRoot) state() rootState {
	f.mu.Lock()
	defer f.mu.Unlock()
	return rootState{append([]string(nil), f.calls...), f.stream, f.prep, f.unit}
}

func (f *fakeRoot) set(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn()
}

func (f *fakeRoot) HasImage(id string) bool { return f.rec("has "+id) == nil }
func (f *fakeRoot) UnpackImage(id string, r io.Reader) error {
	b, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	f.set(func() { f.stream = string(b) })
	return f.rec("unpack " + id)
}
func (f *fakeRoot) MakeDirs(s string) error { return f.rec("dirs " + s) }
func (f *fakeRoot) PrepareRoot(p hostrun.Prepare) error {
	f.set(func() { f.prep = p })
	return f.rec("prepare " + p.Sandbox)
}
func (f *fakeRoot) CleanupRoot(s string) error { return f.rec("cleanup " + s) }
func (f *fakeRoot) StickyReset(k string) error { return f.rec("reset " + k) }
func (f *fakeRoot) ReadFile(s, p string) ([]byte, error) {
	return f.data, f.rec("read " + s + " " + p)
}
func (f *fakeRoot) NetPid(s string) (int, error) { return 77, f.rec("netpid " + s) }
func (f *fakeRoot) StartUnit(u hostrun.UnitRequest) error {
	f.set(func() { f.unit = u })
	return f.rec("start " + u.Unit)
}
func (f *fakeRoot) StopUnit(u string) error  { return f.rec("stop " + u) }
func (f *fakeRoot) UnitActive(u string) bool { return f.rec("active "+u) == nil }

func handleHost(t *testing.T, r Request, root *fakeRoot) Response {
	t.Helper()
	b, err := Encode(r)
	if err != nil {
		t.Fatal(err)
	}
	return Handle(b, hostPol, Doers{Host: root})
}

func TestHandleHost(t *testing.T) {
	root := &fakeRoot{data: make([]byte, maxReadData+10)}
	if r := handleHost(t, hostReq(OpReadFile, HostRequest{Sandbox: hostSB, Path: "/x"}), root); r.Err != "" || len(r.Data) != maxReadData {
		t.Fatalf("%s %d", r.Err, len(r.Data))
	}
	if r := handleHost(t, hostReq(OpNetPid, HostRequest{Sandbox: hostSB}), root); r.Pid != 77 {
		t.Fatal(r)
	}
	if r := handleHost(t, hostReq(OpUnitActive, HostRequest{Unit: hostUnit}), root); !r.Active {
		t.Fatal(r)
	}
	if r := handleHost(t, hostReq(OpUnpackImage, HostRequest{ImageID: imgID}), root); !strings.Contains(r.Err, "no image stream") {
		t.Fatal(r)
	}
	bad := hostReq(OpPrepareRoot, HostRequest{Sandbox: hostSB, ImageID: imgID, Holder: "abcdef0123456789", Hostname: runner,
		Spec: json.RawMessage(`{"Root":"/r","Extra":1}`)})
	if r := handleHost(t, bad, root); !strings.Contains(r.Err, "spec") {
		t.Fatal(r)
	}
	if r := handleHost(t, hostReq(OpStartUnit, HostRequest{Sandbox: hostSB, Unit: hostUnit, NetPid: 42}), root); r.Err != "" ||
		root.unit.Limits != (hostrun.UnitLimits{}) {
		t.Fatal(r, root.unit)
	}
	root.err = errors.New("boom")
	if r := handleHost(t, hostReq(OpStopUnit, HostRequest{Unit: hostUnit}), root); r.Err != "boom" {
		t.Fatal(r)
	}
	if r := handleHost(t, hostReq(OpStopUnit, HostRequest{Unit: "x"}), root); !strings.HasPrefix(r.Err, "refused") {
		t.Fatal(r)
	}
}

// fakeFileCaller runs requests in process, through Handle with the file.
type fakeFileCaller struct{ root *fakeRoot }

func (f fakeFileCaller) Call(r Request) (Response, error) { return f.CallFile(r, nil) }

func (f fakeFileCaller) CallFile(r Request, file *os.File) (Response, error) {
	b, err := Encode(r)
	if err != nil {
		return Response{}, err
	}
	resp := HandleFile(b, file, hostPol, Doers{Host: f.root})
	if resp.Err != "" {
		return resp, errors.New(resp.Err)
	}
	return resp, nil
}

func TestHostClient(t *testing.T) {
	root := &fakeRoot{data: []byte("ID=x\n")}
	checkHostClient(t, HostClient{C: fakeFileCaller{root}, Dir: t.TempDir()}, root)
}

// checkHostClient drives every Root method of c over to root.
func checkHostClient(t *testing.T, c HostClient, root *fakeRoot) {
	t.Helper()
	if c.HasImage(imgID) {
		t.Fatal("image without rootfs")
	}
	if err := os.MkdirAll(filepath.Join(c.Dir, "rootfs", imgID), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(c.Dir, "rootfs", imgID, ".complete"), nil, 0o644); err != nil || !c.HasImage(imgID) {
		t.Fatal("HasImage", err)
	}
	if err := c.UnpackImage(imgID, strings.NewReader("tar bytes")); err != nil || root.state().stream != "tar bytes" {
		t.Fatalf("%q %v", root.state().stream, err)
	}
	sp := rootplan.Spec{Root: "/r", Hostname: runner, Argv: []string{"/init"}, Userns: &rootplan.UsernsSpec{UIDBase: 1}}
	p := hostrun.Prepare{Sandbox: hostSB, ImageID: imgID, Holder: "abcdef0123456789", Sticky: stickyK, ResolvConf: "nameserver 1.1.1.1\n",
		Hostname: runner, Spec: sp}
	if err := c.PrepareRoot(p); err != nil || jsonOf(root.state().prep) != jsonOf(p) {
		t.Fatalf("%+v %v", root.state().prep, err)
	}
	u := hostrun.UnitRequest{Sandbox: hostSB, Unit: hostUnit, Slice: "gha-p.slice", NetPid: 42, Limits: hostrun.UnitLimits{CPUMillis: 500, IOWeight: 7}}
	if err := c.StartUnit(u); err != nil || root.state().unit != u {
		t.Fatalf("%+v %v", root.state().unit, err)
	}
	if b, err := c.ReadFile(hostSB, "/etc/os-release"); err != nil || string(b) != "ID=x\n" {
		t.Fatalf("%q %v", b, err)
	}
	if pid, err := c.NetPid(hostSB); err != nil || pid != 77 {
		t.Fatal(pid, err)
	}
	for _, err := range []error{c.MakeDirs(hostSB), c.CleanupRoot(hostSB), c.StickyReset(stickyK), c.StopUnit(hostUnit)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if !c.UnitActive(hostUnit) || c.UnitActive("x") {
		t.Fatal("UnitActive")
	}
	want := "unpack " + imgID + "|prepare " + hostSB + "|start " + hostUnit + "|read " + hostSB + " /etc/os-release|netpid " + hostSB +
		"|dirs " + hostSB + "|cleanup " + hostSB + "|reset " + stickyK + "|stop " + hostUnit + "|active " + hostUnit
	if got := strings.Join(root.state().calls, "|"); got != want {
		t.Fatalf("%s\nwant %s", got, want)
	}
}

func jsonOf(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// errReader fails after its data.
type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("export failed") }

func TestHostClientUnpackErrors(t *testing.T) {
	root := &fakeRoot{}
	c := HostClient{C: fakeFileCaller{root}}
	// the export fails: the helper sees a short stream; the copy's error wins
	if err := c.UnpackImage(imgID, errReader{}); err == nil || !strings.Contains(err.Error(), "export failed") {
		t.Fatal(err)
	}
	root.err = errors.New("boom")
	if err := c.UnpackImage(imgID, strings.NewReader("x")); err == nil || err.Error() != "boom" {
		t.Fatal(err)
	}
	if err := c.PrepareRoot(hostrun.Prepare{Spec: rootplan.Spec{Env: []string{string([]byte{0xff})}}}); err == nil {
		t.Fatal("refusal lost")
	}
}
