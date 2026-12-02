// Package privhelper is the root side of the adapter's privilege
// separation (gha-scaleset internal/privhelper, rfc GHA-026 §4). With
// `user:` the root parent keeps root and serves the unprivileged adapter
// over a socket pair it made before starting it (fd 3 in the child). No
// socket file, no listener: only the child holds the other end.
//
// The command set is closed and small: the per-job volume operations, the
// runners' disk images (runner.resources.max.diskMB) and the cloned
// volumes' per-runner clones (source.clone).
// Every request is one fixed struct; the helper validates every field and
// builds every path itself from the config it read (never a path from the
// child), so a compromised adapter can ask for nothing beyond "prepare,
// attach into or release this runner's slots or disk" for runners named like its
// runners, with keys shaped like repository keys, into processes in a
// user namespace other than the host's.
package privhelper

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/resources"
)

// Op is a request kind.
type Op string

// The closed command set.
const (
	OpPrepare Op = "jobvol.prepare" // the runner's slot of every kind
	OpAttach  Op = "jobvol.attach"  // one kind's key directory into the runner's slot
	OpRelease Op = "jobvol.release" // detach and remove the runner's slots
	OpSlots   Op = "jobvol.slots"   // runners that have a slot

	OpDiskPrepare Op = "disk.prepare" // create and mount the runner's disk image
	OpDiskRelease Op = "disk.release" // unmount and delete it
	OpDisks       Op = "disk.list"    // runners that have a disk image

	OpClonePrepare Op = "clone.prepare" // the runner's clone of a cloned volume, staged
	OpCloneRelease Op = "clone.release" // remove it
	OpClonePromote Op = "clone.promote" // stage the finished runner's clone as the next base
	OpClones       Op = "clone.list"    // runners that have a clone in the volume's pool
	OpCloneOpen    Op = "clone.open"    // the volume's free-space gate
	OpCloneStats   Op = "clone.stats"   // the volume's pool state (metrics)
)

// Request is one command. Only the fields of its Op are used.
type Request struct {
	Op     Op       `json:"op"`
	Runner string   `json:"runner,omitempty"`
	Kind   string   `json:"kind,omitempty"`   // Attach
	Key    []string `json:"key,omitempty"`    // Attach: the key parts
	Pid    int      `json:"pid,omitempty"`    // Attach: the runner's init
	Volume string   `json:"volume,omitempty"` // clone ops: the cloned volume's name
	// Container: res ops: the runner's engine id (64 hex)
	Container string `json:"container,omitempty"`
	HostRequest
}

// Response is OK, or the error text; Dir for OpAttach, Names for OpSlots,
// OpDisks and OpClones; Result and Reason for OpClonePromote; Seconds for
// OpClonePrepare; Stats for OpCloneStats; Open and Dir (the reason) for
// OpCloneOpen.
type Response struct {
	Err    string   `json:"err,omitempty"`
	Dir    string   `json:"dir,omitempty"`
	Names  []string `json:"names,omitempty"`
	Result string   `json:"result,omitempty"`
	Reason string   `json:"reason,omitempty"`
	// Seconds: OpClonePrepare's clone time (< 0: the clone existed)
	Seconds float64         `json:"seconds,omitempty"`
	Stats   *clonemgr.Stats `json:"stats,omitempty"`
	Open    bool            `json:"open,omitempty"`
	Active  bool            `json:"active,omitempty"` // OpUnitActive
	Data    []byte          `json:"data,omitempty"`   // OpReadFile
	Pid     int             `json:"pid,omitempty"`    // OpNetPid
	// Sizes: OpResDisk, bytes by mount; Nested: OpResNested
	Sizes  map[string]int64   `json:"sizes,omitempty"`
	Nested []resources.Nested `json:"nested,omitempty"`
}

// Policy is what the root parent knows from its own config.
type Policy struct {
	NamePrefix []string    // every profile's runner.namePrefix: runners are one + 8 hex digits
	Kinds      []string    // the configured per-job volume kinds (none: no jobvol op)
	Disk       bool        // runner.resources.max.diskMB is set (else: no disk op)
	Clones     []string    // the cloned volumes' names (none: no clone op)
	Host       *HostPolicy // runtime host (nil: no host op)
	// Sandboxes: every profile's container prefix (engine prefix + owner
	// + "."): res ops read containers named one + a runner name (none: no
	// res op).
	Sandboxes []string
}

// maxKeyParts bounds a key (the workflow kind has three).
const maxKeyParts = 3

// Validate checks a request against the policy; it never touches the system.
func (p Policy) Validate(r Request) error {
	if isHost(r.Op) {
		return p.validHost(r)
	}
	if isRes(r.Op) {
		return p.validRes(r)
	}
	if err := p.enabled(r.Op); err != nil {
		return err
	}
	switch r.Op {
	case OpSlots, OpDisks:
		return nil
	case OpPrepare, OpRelease, OpDiskPrepare, OpDiskRelease:
		return p.validRunner(r.Runner)
	case OpClones, OpCloneOpen, OpCloneStats:
		return p.validVolume(r.Volume)
	case OpClonePrepare, OpCloneRelease, OpClonePromote:
		if err := p.validVolume(r.Volume); err != nil {
			return err
		}
		return p.validRunner(r.Runner)
	}
	return p.validAttach(r)
}

func (p Policy) validVolume(name string) error {
	if !slices.Contains(p.Clones, name) {
		return fmt.Errorf("volume %q: not a configured cloned volume", name)
	}
	return nil
}

// enabled refuses unknown ops and those of a feature not configured.
func (p Policy) enabled(op Op) error {
	switch op {
	case OpSlots, OpPrepare, OpRelease, OpAttach:
		if len(p.Kinds) == 0 {
			return fmt.Errorf("op %q: no per-job volumes configured", op)
		}
	case OpDisks, OpDiskPrepare, OpDiskRelease:
		if !p.Disk {
			return fmt.Errorf("op %q: no runner disk configured", op)
		}
	case OpClonePrepare, OpCloneRelease, OpClonePromote, OpClones, OpCloneOpen, OpCloneStats:
		if len(p.Clones) == 0 {
			return fmt.Errorf("op %q: no cloned volume configured", op)
		}
	default:
		return fmt.Errorf("unknown op %q", op)
	}
	return nil
}

var hex8 = regexp.MustCompile(`^[0-9a-f]{8}$`)

func (p Policy) validRunner(name string) error {
	for _, pre := range p.NamePrefix {
		if id, ok := strings.CutPrefix(name, pre); ok && pre != "" && hex8.MatchString(id) {
			return nil
		}
	}
	return fmt.Errorf("runner %q: not a runner name", name)
}

func (p Policy) validAttach(r Request) error {
	if err := p.validRunner(r.Runner); err != nil {
		return err
	}
	if !slices.Contains(p.Kinds, r.Kind) {
		return fmt.Errorf("kind %q: not a configured job volume", r.Kind)
	}
	if len(r.Key) == 0 || len(r.Key) > maxKeyParts {
		return fmt.Errorf("key %q: want 1-%d parts", strings.Join(r.Key, "/"), maxKeyParts)
	}
	if _, err := jobvol.KeyDir("/", r.Key...); err != nil {
		return err
	}
	if r.Pid <= 1 {
		return fmt.Errorf("pid %d: not a runner", r.Pid)
	}
	return nil
}

// Encode one message (one SEQPACKET datagram).
func Encode(v any) ([]byte, error) { return json.Marshal(v) }

// Decode a request strictly (unknown fields are refused).
func Decode(b []byte) (Request, error) {
	var r Request
	err := decodeStrict(b, &r)
	return r, err
}

func decodeStrict(b []byte, v any) error {
	d := json.NewDecoder(strings.NewReader(string(b)))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return errors.New("privhelper: trailing data")
	}
	return nil
}
