package privhelper

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/gha/resources"
)

// Resource metrics' root reads (gha-scaleset rfc GHA-008/012): the runner's
// Docker and Sysbox data dirs are root's, so the unprivileged adapter asks.
const (
	OpResDisk   Op = "res.disk"   // the runner's disk use by mount (Sizes)
	OpResNested Op = "res.nested" // the runner's nested containers (Nested)
)

// maxNested bounds a res.nested answer (one message).
const maxNested = 1000

// ResReader reads a runner container's host dirs (resources.Host).
type ResReader interface {
	Name(id string) string
	DiskUsage(id string) map[string]int64
	Nested(id string) ([]resources.Nested, error)
}

var _ ResReader = (*resources.Host)(nil)

var hex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

func isRes(op Op) bool { return strings.HasPrefix(string(op), "res.") }

// validRes checks a res op's shape; doRes checks the container is ours.
func (p Policy) validRes(r Request) error {
	if r.Op != OpResDisk && r.Op != OpResNested {
		return fmt.Errorf("unknown op %q", r.Op)
	}
	if len(p.Sandboxes) == 0 {
		return fmt.Errorf("op %q: resource metrics are not configured", r.Op)
	}
	if !hex64.MatchString(r.Container) {
		return fmt.Errorf("container %q: not a container id", r.Container)
	}
	return nil
}

// ours: name is a runner sandbox (a Sandboxes prefix + a runner name).
func (p Policy) ours(name string) error {
	for _, pre := range p.Sandboxes {
		if n, ok := strings.CutPrefix(name, pre); ok && pre != "" && p.validRunner(n) == nil {
			return nil
		}
	}
	return fmt.Errorf("container %q: not a runner", name)
}

func doRes(r Request, p Policy, rr ResReader) (Response, error) {
	if err := p.ours(rr.Name(r.Container)); err != nil {
		return Response{}, err
	}
	if r.Op == OpResDisk {
		return Response{Sizes: rr.DiskUsage(r.Container)}, nil
	}
	ns, err := rr.Nested(r.Container)
	if len(ns) > maxNested {
		ns = ns[:maxNested]
	}
	return Response{Nested: ns}, err
}

// ResClient is the resource reads through the root helper.
type ResClient struct{ C Caller }

// DiskUsage asks for a runner's disk use (nil on error).
func (c ResClient) DiskUsage(id string) map[string]int64 {
	resp, err := c.C.Call(Request{Op: OpResDisk, Container: id})
	if err != nil {
		return nil
	}
	return resp.Sizes
}

// Nested asks for a runner's nested containers.
func (c ResClient) Nested(id string) ([]resources.Nested, error) {
	resp, err := c.C.Call(Request{Op: OpResNested, Container: id})
	return resp.Nested, err
}
