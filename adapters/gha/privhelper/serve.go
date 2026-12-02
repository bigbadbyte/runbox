package privhelper

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/rundisk"
	"github.com/bigbadbyte/runbox/hostrun"
)

// Doers do the validated requests: Vols the per-job volume ops, Disk the
// disk ops, Clones the cloned volume ops, Host runtime host's root side.
// The policy refuses the ops of a feature that isn't set.
type Doers struct {
	Vols   jobvol.Manager
	Disk   rundisk.Manager
	Clones clonemgr.Doer
	Host   hostrun.Root
	Res    ResReader
}

// Endpoint is one end of the pair (Conn on Linux; fakes in tests). Recv
// returns a file passed along with the request (nil if none); the caller
// closes it.
type Endpoint interface {
	Recv() ([]byte, *os.File, error)
	Reply(Response) error
}

// Serve answers requests until the child closes its end (nil) or the
// connection fails. Every request is validated against pol before m runs it.
func Serve(c Endpoint, pol Policy, m Doers) error {
	for {
		b, f, err := c.Recv()
		if errors.Is(err, ErrClosed) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("privhelper: receive: %w", err)
		}
		resp := HandleFile(b, f, pol, m)
		if f != nil {
			_ = f.Close()
		}
		if err := c.Reply(resp); err != nil {
			return fmt.Errorf("privhelper: reply: %w", err)
		}
	}
}

// Handle runs one raw request: decode, validate, do.
func Handle(b []byte, pol Policy, m Doers) Response { return HandleFile(b, nil, pol, m) }

// HandleFile is Handle with the file passed along (OpUnpackImage's stream;
// ignored by every other op).
func HandleFile(b []byte, f *os.File, pol Policy, m Doers) Response {
	r, err := Decode(b)
	if err == nil {
		err = pol.Validate(r)
	}
	if err != nil {
		return Response{Err: "refused: " + err.Error()}
	}
	resp, err := do(r, f, pol, m)
	if err != nil {
		resp.Err = err.Error()
	}
	return resp
}

func do(r Request, f *os.File, pol Policy, m Doers) (Response, error) {
	if isRes(r.Op) {
		return doRes(r, pol, m.Res)
	}
	if strings.HasPrefix(string(r.Op), "clone.") {
		return doClone(r, m.Clones)
	}
	if isHost(r.Op) {
		return doHost(r, f, m.Host)
	}
	switch r.Op {
	case OpPrepare:
		return Response{}, m.Vols.Prepare(r.Runner)
	case OpAttach:
		dir, err := m.Vols.Attach(r.Runner, r.Kind, r.Key, r.Pid)
		return Response{Dir: dir}, err
	case OpRelease:
		return Response{}, m.Vols.Release(r.Runner)
	case OpSlots:
		names, err := m.Vols.Slots()
		return Response{Names: names}, err
	case OpDiskPrepare:
		return Response{}, m.Disk.Prepare(r.Runner)
	case OpDiskRelease:
		return Response{}, m.Disk.Release(r.Runner)
	default: // OpDisks (Validate admits nothing else)
		names, err := m.Disk.Disks()
		return Response{Names: names}, err
	}
}

func doClone(r Request, c clonemgr.Doer) (Response, error) {
	switch r.Op {
	case OpClonePrepare:
		secs, err := c.Prepare(r.Volume, r.Runner)
		return Response{Seconds: secs}, err
	case OpCloneRelease:
		return Response{}, c.Release(r.Volume, r.Runner)
	case OpClonePromote:
		res, err := c.Promote(r.Volume, r.Runner)
		return Response{Result: res.Result, Reason: res.Reason}, err
	case OpClones:
		names, err := c.Runners(r.Volume)
		return Response{Names: names}, err
	case OpCloneStats:
		st, err := c.Stats(r.Volume)
		return Response{Stats: &st}, err
	default: // OpCloneOpen
		open, why, err := c.Open(r.Volume)
		return Response{Open: open, Dir: why}, err
	}
}

// Caller is a request/response round trip (Conn on Linux).
type Caller interface {
	Call(Request) (Response, error)
}

// Client is jobvol.Manager through the root helper (the unprivileged side).
type Client struct{ C Caller }

var _ jobvol.Manager = Client{}

// Prepare implements jobvol.Manager.
func (c Client) Prepare(runner string) error {
	_, err := c.C.Call(Request{Op: OpPrepare, Runner: runner})
	return err
}

// Attach implements jobvol.Manager.
func (c Client) Attach(runner, kind string, key []string, pid int) (string, error) {
	resp, err := c.C.Call(Request{Op: OpAttach, Runner: runner, Kind: kind, Key: key, Pid: pid})
	return resp.Dir, err
}

// Release implements jobvol.Manager.
func (c Client) Release(runner string) error {
	_, err := c.C.Call(Request{Op: OpRelease, Runner: runner})
	return err
}

// Slots implements jobvol.Manager.
func (c Client) Slots() ([]string, error) {
	resp, err := c.C.Call(Request{Op: OpSlots})
	return resp.Names, err
}

// DiskClient is rundisk.Manager through the root helper.
type DiskClient struct{ C Caller }

var _ rundisk.Manager = DiskClient{}

// Prepare implements rundisk.Manager.
func (c DiskClient) Prepare(runner string) error {
	_, err := c.C.Call(Request{Op: OpDiskPrepare, Runner: runner})
	return err
}

// Release implements rundisk.Manager.
func (c DiskClient) Release(runner string) error {
	_, err := c.C.Call(Request{Op: OpDiskRelease, Runner: runner})
	return err
}

// Disks implements rundisk.Manager.
func (c DiskClient) Disks() ([]string, error) {
	resp, err := c.C.Call(Request{Op: OpDisks})
	return resp.Names, err
}

// CloneClient is clonemgr.Doer through the root helper.
type CloneClient struct{ C Caller }

var _ clonemgr.Doer = CloneClient{}

// Prepare implements clonemgr.Doer.
func (c CloneClient) Prepare(volume, runner string) (float64, error) {
	resp, err := c.C.Call(Request{Op: OpClonePrepare, Volume: volume, Runner: runner})
	if err != nil {
		return -1, err
	}
	return resp.Seconds, nil
}

// Release implements clonemgr.Doer.
func (c CloneClient) Release(volume, runner string) error {
	_, err := c.C.Call(Request{Op: OpCloneRelease, Volume: volume, Runner: runner})
	return err
}

// Promote implements clonemgr.Doer.
func (c CloneClient) Promote(volume, runner string) (clonemgr.Promotion, error) {
	resp, err := c.C.Call(Request{Op: OpClonePromote, Volume: volume, Runner: runner})
	if resp.Result == "" && err != nil {
		resp.Result = "failed"
	}
	return clonemgr.Promotion{Result: resp.Result, Reason: resp.Reason}, err
}

// Stats implements clonemgr.Doer.
func (c CloneClient) Stats(volume string) (clonemgr.Stats, error) {
	resp, err := c.C.Call(Request{Op: OpCloneStats, Volume: volume})
	if resp.Stats == nil {
		return clonemgr.Stats{}, err
	}
	return *resp.Stats, err
}

// Runners implements clonemgr.Doer.
func (c CloneClient) Runners(volume string) ([]string, error) {
	resp, err := c.C.Call(Request{Op: OpClones, Volume: volume})
	return resp.Names, err
}

// Open implements clonemgr.Doer.
func (c CloneClient) Open(volume string) (bool, string, error) {
	resp, err := c.C.Call(Request{Op: OpCloneOpen, Volume: volume})
	return resp.Open, resp.Dir, err
}
