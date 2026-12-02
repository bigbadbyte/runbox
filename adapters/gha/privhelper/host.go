package privhelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox/hostrun"
)

// The host runtime's root operations (gha-scaleset's host.* set, rfc
// GHA-026 §4): runtime host's runners are module hostrun sandboxes whose
// root side (hostrun.Local) runs here.
const (
	// OpUnpackImage: unpack the image export tar arriving on the passed fd
	// (SCM_RIGHTS) into rootfs/<ImageID>. The helper never talks to Docker.
	OpUnpackImage Op = "host.unpackImage"
	// OpPrepareRoot: the runner's overlay root on rootfs/<ImageID> plus the
	// files inside (given as data, written by the helper to paths it builds).
	OpPrepareRoot Op = "host.prepareRoot"
	OpMakeDirs    Op = "host.makeDirs"    // the runner's directory tree (before its holder)
	OpCleanupRoot Op = "host.cleanupRoot" // unmount and delete it (sticky: keep its state)
	OpStickyReset Op = "host.stickyReset" // drop a sticky key's kept state
	OpStartUnit   Op = "host.startUnit"   // the runner's systemd service
	OpStopUnit    Op = "host.stopUnit"
	OpUnitActive  Op = "host.unitActive"
	OpReadFile    Op = "host.readFile" // small file from the runner's root
	OpNetPid      Op = "host.netPid"   // the pid holding a userns runner's network namespace
)

// HostRequest is the host ops' part of a Request.
type HostRequest struct {
	Sandbox    string              `json:"sandbox,omitempty"`    // every op but StickyReset and the unit ops
	ImageID    string              `json:"imageID,omitempty"`    // Unpack, PrepareRoot
	Holder     string              `json:"holder,omitempty"`     // PrepareRoot: the holder's engine id
	Sticky     string              `json:"sticky,omitempty"`     // PrepareRoot, StickyReset: the key
	ResolvConf string              `json:"resolvConf,omitempty"` // PrepareRoot
	Hostname   string              `json:"hostname,omitempty"`   // PrepareRoot: the runner name
	Spec       json.RawMessage     `json:"spec,omitempty"`       // PrepareRoot: rootplan.Spec, checked by Local
	Path       string              `json:"path,omitempty"`       // ReadFile: absolute path inside the runner
	Unit       string              `json:"unit,omitempty"`       // unit ops: UnitPrefix + 12 hex
	Slice      string              `json:"slice,omitempty"`      // StartUnit: one of the root phase's slices
	NetPid     int                 `json:"netPid,omitempty"`     // StartUnit: the runner's holder
	Limits     *hostrun.UnitLimits `json:"limits,omitempty"`     // StartUnit
}

// HostPolicy: what the root parent knows of host runners from its own
// config. Sandboxes are a Prefix + a runner name (a Policy.NamePrefix + 8 hex).
type HostPolicy struct {
	Prefix     []string        // the engine's container prefix + each profile's owner + "."
	UnitPrefix string          // gha-host-runner-
	Slices     map[string]bool // slices the root phase made ("" = system.slice)
	Sticky     []string        // the profiles' sticky keys (none: runner.sticky off)
}

// maxReadData bounds OpReadFile's data (gha-scaleset's 64 KiB).
const maxReadData = 64 << 10

var (
	hexID  = regexp.MustCompile(`^[0-9a-f]{12,64}$`)
	hex12  = regexp.MustCompile(`^[0-9a-f]{12}$`)
	hostOp = map[Op]func(Policy, Request) error{
		OpUnpackImage: validUnpack, OpPrepareRoot: validPrepare, OpMakeDirs: validSandbox, OpCleanupRoot: validSandbox,
		OpStickyReset: validStickyReset, OpStartUnit: validStart, OpStopUnit: validUnit, OpUnitActive: validUnit,
		OpReadFile: validRead, OpNetPid: validSandbox,
	}
)

func isHost(op Op) bool { return strings.HasPrefix(string(op), "host.") }

// validHost checks a host op.
func (p Policy) validHost(r Request) error {
	check, ok := hostOp[r.Op]
	if !ok {
		return fmt.Errorf("unknown op %q", r.Op)
	}
	if p.Host == nil {
		return fmt.Errorf("op %q: runtime host is not configured", r.Op)
	}
	return check(p, r)
}

// runnerOf: the runner name of a sandbox name, if it is one of ours.
func (p Policy) runnerOf(sandbox string) (string, error) {
	for _, pre := range p.Host.Prefix {
		if name, ok := strings.CutPrefix(sandbox, pre); ok && pre != "" && p.validRunner(name) == nil {
			return name, nil
		}
	}
	return "", fmt.Errorf("sandbox %q: not a runner", sandbox)
}

func validSandbox(p Policy, r Request) error {
	_, err := p.runnerOf(r.Sandbox)
	return err
}

func validUnpack(_ Policy, r Request) error {
	if !hostrun.ValidImageID(r.ImageID) {
		return fmt.Errorf("image id %q: not an image id", r.ImageID)
	}
	return nil
}

func (p Policy) validSticky(key string) error {
	if !slices.Contains(p.Host.Sticky, key) {
		return fmt.Errorf("sticky key %q: not a configured one", key)
	}
	return nil
}

func validStickyReset(p Policy, r Request) error { return p.validSticky(r.Sticky) }

func validPrepare(p Policy, r Request) error {
	name, err := p.runnerOf(r.Sandbox)
	if err != nil {
		return err
	}
	if r.Hostname != name {
		return fmt.Errorf("hostname %q: not the runner's", r.Hostname)
	}
	if r.Sticky != "" {
		if err := p.validSticky(r.Sticky); err != nil {
			return err
		}
	}
	if !hostrun.ValidImageID(r.ImageID) || !hexID.MatchString(r.Holder) || len(r.ResolvConf) > 4096 || len(r.Spec) == 0 {
		return errors.New("prepare: bad image id, holder, resolv.conf or spec")
	}
	return nil
}

func validRead(p Policy, r Request) error {
	if _, err := p.runnerOf(r.Sandbox); err != nil {
		return err
	}
	if !filepath.IsAbs(r.Path) || filepath.Clean(r.Path) != r.Path || r.Path == "/" {
		return fmt.Errorf("read: path %q", r.Path)
	}
	return nil
}

func validUnit(p Policy, r Request) error {
	id, ok := strings.CutPrefix(r.Unit, p.Host.UnitPrefix)
	if !ok || p.Host.UnitPrefix == "" || !hex12.MatchString(id) {
		return fmt.Errorf("unit %q: not a runner unit", r.Unit)
	}
	return nil
}

func validStart(p Policy, r Request) error {
	if err := validSandbox(p, r); err != nil {
		return err
	}
	if err := validUnit(p, r); err != nil {
		return err
	}
	if !p.Host.Slices[r.Slice] {
		return fmt.Errorf("slice %q: not a runner slice", r.Slice)
	}
	if l := r.Limits; r.NetPid <= 1 || l != nil && (l.CPUMillis < 0 || l.MemoryBytes < 0 || l.Pids < 0 || l.CPUShares < 0 || l.MemoryLowBytes < 0) {
		return errors.New("start: bad pid or limits")
	}
	return nil
}

// doHost runs a validated host op on root (hostrun.Local); f is the
// passed image stream (OpUnpackImage only).
func doHost(r Request, f *os.File, root hostrun.Root) (Response, error) {
	switch r.Op {
	case OpUnpackImage:
		if f == nil {
			return Response{}, errors.New("unpack: no image stream")
		}
		return Response{}, root.UnpackImage(r.ImageID, f)
	case OpPrepareRoot:
		return Response{}, prepareRoot(r.HostRequest, root)
	case OpMakeDirs:
		return Response{}, root.MakeDirs(r.Sandbox)
	case OpCleanupRoot:
		return Response{}, root.CleanupRoot(r.Sandbox)
	case OpStickyReset:
		return Response{}, root.StickyReset(r.Sticky)
	case OpStartUnit:
		return Response{}, root.StartUnit(hostrun.UnitRequest{Sandbox: r.Sandbox, Unit: r.Unit, Slice: r.Slice, NetPid: r.NetPid,
			Limits: deref(r.Limits)})
	case OpStopUnit:
		return Response{}, root.StopUnit(r.Unit)
	case OpUnitActive:
		return Response{Active: root.UnitActive(r.Unit)}, nil
	case OpReadFile:
		data, err := root.ReadFile(r.Sandbox, r.Path)
		return Response{Data: data[:min(len(data), maxReadData)]}, err
	default: // OpNetPid (validHost admits nothing else)
		pid, err := root.NetPid(r.Sandbox)
		return Response{Pid: pid}, err
	}
}

func deref(l *hostrun.UnitLimits) hostrun.UnitLimits {
	if l == nil {
		return hostrun.UnitLimits{}
	}
	return *l
}

// prepareRoot decodes the spec strictly; Local checks its root and binds.
func prepareRoot(r HostRequest, root hostrun.Root) error {
	p := hostrun.Prepare{Sandbox: r.Sandbox, ImageID: r.ImageID, Holder: r.Holder, Sticky: r.Sticky, ResolvConf: r.ResolvConf,
		Hostname: r.Hostname}
	if err := decodeStrict(r.Spec, &p.Spec); err != nil {
		return fmt.Errorf("prepare: spec: %w", err)
	}
	return root.PrepareRoot(p)
}

// FileCaller is a Caller that can pass a file along (Conn on Linux).
type FileCaller interface {
	Caller
	CallFile(Request, *os.File) (Response, error)
}

// HostClient is hostrun.Root through the root helper (the dropped
// child's side). Dir is runner.sandbox.host.dir (HasImage stats it).
type HostClient struct {
	C   FileCaller
	Dir string
}

var _ hostrun.Root = HostClient{}

func (c HostClient) call(h HostRequest, op Op) (Response, error) {
	return c.C.Call(Request{Op: op, HostRequest: h})
}

func (c HostClient) do(h HostRequest, op Op) error {
	_, err := c.call(h, op)
	return err
}

// HasImage: rootfs/<id>/.complete exists (traversable for everyone).
func (c HostClient) HasImage(id string) bool { return hostrun.Unpacked(c.Dir, id) }

// UnpackImage streams r to the helper over a pipe passed along.
func (c HostClient) UnpackImage(id string, r io.Reader) error {
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		_, err := io.Copy(pw, r)
		_ = pw.Close()
		done <- err
	}()
	_, callErr := c.C.CallFile(Request{Op: OpUnpackImage, HostRequest: HostRequest{ImageID: id}}, pr)
	_ = pr.Close()
	copyErr := <-done
	if callErr != nil {
		return callErr
	}
	return copyErr
}

// PrepareRoot sends the spec; the helper checks it.
func (c HostClient) PrepareRoot(p hostrun.Prepare) error {
	b, err := json.Marshal(p.Spec)
	if err != nil {
		return err
	}
	return c.do(HostRequest{Sandbox: p.Sandbox, ImageID: p.ImageID, Holder: p.Holder, Sticky: p.Sticky, ResolvConf: p.ResolvConf,
		Hostname: p.Hostname, Spec: b}, OpPrepareRoot)
}

// MakeDirs asks the helper.
func (c HostClient) MakeDirs(sandbox string) error {
	return c.do(HostRequest{Sandbox: sandbox}, OpMakeDirs)
}

// CleanupRoot asks the helper.
func (c HostClient) CleanupRoot(sandbox string) error {
	return c.do(HostRequest{Sandbox: sandbox}, OpCleanupRoot)
}

// StickyReset asks the helper.
func (c HostClient) StickyReset(key string) error {
	return c.do(HostRequest{Sticky: key}, OpStickyReset)
}

// ReadFile asks the helper (at most 64 KiB).
func (c HostClient) ReadFile(sandbox, path string) ([]byte, error) {
	r, err := c.call(HostRequest{Sandbox: sandbox, Path: path}, OpReadFile)
	return r.Data, err
}

// NetPid asks the helper.
func (c HostClient) NetPid(sandbox string) (int, error) {
	r, err := c.call(HostRequest{Sandbox: sandbox}, OpNetPid)
	return r.Pid, err
}

// StartUnit asks the helper.
func (c HostClient) StartUnit(u hostrun.UnitRequest) error {
	l := u.Limits
	return c.do(HostRequest{Sandbox: u.Sandbox, Unit: u.Unit, Slice: u.Slice, NetPid: u.NetPid, Limits: &l}, OpStartUnit)
}

// StopUnit asks the helper.
func (c HostClient) StopUnit(unit string) error { return c.do(HostRequest{Unit: unit}, OpStopUnit) }

// UnitActive asks the helper (false on error).
func (c HostClient) UnitActive(unit string) bool {
	r, err := c.call(HostRequest{Unit: unit}, OpUnitActive)
	return err == nil && r.Active
}
