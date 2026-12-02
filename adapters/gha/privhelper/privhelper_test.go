package privhelper

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
)

var pol = Policy{NamePrefix: []string{"gha-"}, Kinds: []string{jobvol.KindRepo, jobvol.KindWorkflow}, Disk: true}

const runner = "gha-0123abcd"

func TestValidate(t *testing.T) {
	ok := []Request{
		{Op: OpSlots},
		{Op: OpPrepare, Runner: runner},
		{Op: OpRelease, Runner: runner},
		{Op: OpAttach, Runner: runner, Kind: jobvol.KindWorkflow, Key: []string{"o", "r", "ci"}, Pid: 42},
		{Op: OpDisks},
		{Op: OpDiskPrepare, Runner: runner},
		{Op: OpDiskRelease, Runner: runner},
	}
	for _, r := range ok {
		if err := pol.Validate(r); err != nil {
			t.Fatalf("%+v: %v", r, err)
		}
	}
	attach := func(f func(*Request)) Request {
		r := Request{Op: OpAttach, Runner: runner, Kind: jobvol.KindRepo, Key: []string{"o", "r"}, Pid: 42}
		f(&r)
		return r
	}
	bad := []Request{
		{Op: "mount"},
		{Op: OpPrepare, Runner: "gha-0123abcd/../x"},
		{Op: OpRelease, Runner: "other-0123abcd"},
		{Op: OpPrepare, Runner: "gha-0123ABCD"},
		attach(func(r *Request) { r.Runner = "gha-1" }),
		attach(func(r *Request) { r.Kind = "shared" }),
		attach(func(r *Request) { r.Key = nil }),
		attach(func(r *Request) { r.Key = []string{"a", "b", "c", "d"} }),
		attach(func(r *Request) { r.Key = []string{"..", "r"} }),
		attach(func(r *Request) { r.Pid = 1 }),
		{Op: OpDiskPrepare, Runner: "../" + runner},
	}
	for _, r := range bad {
		if err := pol.Validate(r); err == nil {
			t.Fatalf("accepted %+v", r)
		}
	}
	if err := (Policy{Kinds: pol.Kinds}).Validate(Request{Op: OpPrepare, Runner: "0123abcd"}); err == nil {
		t.Fatal("empty prefix accepts everything")
	}
}

// An op of a feature the root parent's config doesn't have is refused.
func TestValidateFeatureOff(t *testing.T) {
	vols := Policy{NamePrefix: []string{"gha-"}, Kinds: pol.Kinds}
	for _, op := range []Op{OpDisks, OpDiskPrepare, OpDiskRelease} {
		if err := vols.Validate(Request{Op: op, Runner: runner}); err == nil || !strings.Contains(err.Error(), "no runner disk") {
			t.Fatalf("%s: %v", op, err)
		}
	}
	disk := Policy{NamePrefix: []string{"gha-"}, Disk: true}
	for _, op := range []Op{OpSlots, OpPrepare, OpRelease, OpAttach} {
		if err := disk.Validate(Request{Op: op, Runner: runner}); err == nil || !strings.Contains(err.Error(), "no per-job volumes") {
			t.Fatalf("%s: %v", op, err)
		}
	}
}

func TestDecode(t *testing.T) {
	if r, err := Decode([]byte(`{"op":"jobvol.slots"}`)); err != nil || r.Op != OpSlots {
		t.Fatalf("%+v %v", r, err)
	}
	for _, b := range []string{`{"op":"jobvol.slots"}{}`, `{"op":"jobvol.slots"} x`, `{"op":"x","source":"/"}`, `nope`} {
		if _, err := Decode([]byte(b)); err == nil {
			t.Fatalf("accepted %s", b)
		}
	}
}

// fakeManager records calls; err fails every one.
type fakeManager struct {
	calls []string
	err   error
}

func (f *fakeManager) Prepare(r string) error { f.calls = append(f.calls, "prepare "+r); return f.err }
func (f *fakeManager) Release(r string) error { f.calls = append(f.calls, "release "+r); return f.err }
func (f *fakeManager) Slots() ([]string, error) {
	f.calls = append(f.calls, "slots")
	return []string{runner}, f.err
}
func (f *fakeManager) Disks() ([]string, error) {
	f.calls = append(f.calls, "disks")
	return []string{runner}, f.err
}
func (f *fakeManager) Attach(r, kind string, key []string, pid int) (string, error) {
	f.calls = append(f.calls, "attach "+r+" "+kind+" "+strings.Join(key, "/"))
	return "/b/" + strings.Join(key, "/"), f.err
}

func TestHandle(t *testing.T) {
	m := &fakeManager{}
	if resp := Handle([]byte(`{"op":"jobvol.prepare","runner":"x"}`), pol, Doers{Vols: m}); !strings.HasPrefix(resp.Err, "refused") || len(m.calls) != 0 {
		t.Fatalf("%+v %q", resp, m.calls)
	}
	if resp := Handle([]byte(`garbage`), pol, Doers{Vols: m}); !strings.HasPrefix(resp.Err, "refused") {
		t.Fatalf("%+v", resp)
	}
	m.err = errors.New("boom")
	if resp := Handle([]byte(`{"op":"jobvol.release","runner":"`+runner+`"}`), pol, Doers{Vols: m}); resp.Err != "boom" {
		t.Fatalf("%+v", resp)
	}
}

// fakeEndpoint feeds msgs, then fails with end.
type fakeEndpoint struct {
	msgs     [][]byte
	end      error
	replyErr error
	replies  []Response
}

func (f *fakeEndpoint) Recv() ([]byte, *os.File, error) {
	if len(f.msgs) == 0 {
		return nil, nil, f.end
	}
	b := f.msgs[0]
	f.msgs = f.msgs[1:]
	return b, nil, nil
}

func (f *fakeEndpoint) Reply(r Response) error {
	f.replies = append(f.replies, r)
	return f.replyErr
}

func TestServeEnds(t *testing.T) {
	e := &fakeEndpoint{msgs: [][]byte{[]byte(`{"op":"jobvol.slots"}`)}, end: ErrClosed}
	if err := Serve(e, pol, Doers{Vols: &fakeManager{}}); err != nil || len(e.replies) != 1 || !slices.Equal(e.replies[0].Names, []string{runner}) {
		t.Fatalf("%v %+v", err, e.replies)
	}
	if err := Serve(&fakeEndpoint{end: errors.New("io")}, pol, Doers{Vols: &fakeManager{}}); err == nil {
		t.Fatal("receive error lost")
	}
	e = &fakeEndpoint{msgs: [][]byte{[]byte(`{}`)}, replyErr: errors.New("io")}
	if err := Serve(e, pol, Doers{Vols: &fakeManager{}}); err == nil {
		t.Fatal("reply error lost")
	}
}
