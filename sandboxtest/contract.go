package sandboxtest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/bigbadbyte/runbox"
)

// Harness tells Contract how to drive one driver.
type Harness struct {
	// New returns a fresh backend. Required.
	New func(t *testing.T) sandbox.Backend
	// Restart returns a new backend value that sees the sandboxes of b, as
	// after a restart of the caller (the Inventory clause); nil = reuse b.
	Restart func(t *testing.T, b sandbox.Backend) sandbox.Backend
	// Spec returns a valid spec for owner/name on this backend. nil =
	// sandbox.Spec{Owner: owner, Name: name}.
	Spec func(owner, name string) sandbox.Spec
	// Env is the environment for test processes (default: a PATH).
	Env []string
}

func (h Harness) spec(owner, name string) sandbox.Spec {
	if h.Spec != nil {
		return h.Spec(owner, name)
	}
	return sandbox.Spec{Owner: owner, Name: name}
}

func (h Harness) env() []string {
	if h.Env != nil {
		return h.Env
	}
	return []string{"PATH=/usr/local/bin:/usr/bin:/bin"}
}

// check is one contract clause. It returns an error instead of failing t so
// the clauses themselves can be tested against broken backends.
type check func(t *testing.T, h Harness) error

var clauses = []struct {
	name string
	run  check
}{
	{"ExecOutputAndExitCode", checkExec},
	{"StderrSeparate", checkStderr},
	{"RejectsUnsupportedSpec", checkUnsupported},
	{"RejectsInvalidSpec", checkInvalid},
	{"RemoveIsIdempotentAndFinal", checkRemove},
	{"Inventory", checkInventory},
}

// errSkip marks a clause that does not apply to the backend.
var errSkip = errors.New("not applicable")

// Contract runs the behaviour every sandbox driver must have. Live drivers
// call it behind their opt-in environment checks.
func Contract(t *testing.T, h Harness) {
	t.Helper()
	for _, c := range clauses {
		t.Run(c.name, func(t *testing.T) {
			err := c.run(t, h)
			if errors.Is(err, errSkip) {
				t.Skip(err.Error())
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func create(t *testing.T, b sandbox.Backend, s sandbox.Spec) (sandbox.Sandbox, error) {
	sb, err := b.Create(context.Background(), s)
	if err != nil {
		return nil, fmt.Errorf("Create(%s/%s): %w", s.Owner, s.Name, err)
	}
	t.Cleanup(func() { _ = sb.Remove(context.Background()) })
	return sb, nil
}

func uniqueName(prefix string) string {
	return prefix + "-" + strings.ReplaceAll(time.Now().Format("150405.000000000"), ".", "")
}

func checkExec(t *testing.T, h Harness) error {
	b := h.New(t)
	sb, err := create(t, b, h.spec("owner-a", uniqueName("exec")))
	if err != nil {
		return err
	}
	if sb.ID() == "" {
		return errors.New("sandbox ID must not be empty")
	}
	opts := sandbox.RunOptions{MergeStderr: !b.Features().Has(sandbox.FeatureStderr)}
	res, err := sandbox.Run(context.Background(), sb, sandbox.ProcessSpec{
		Args: []string{"sh", "-c", "echo contract-ok; exit 3"}, Env: h.env(),
	}, opts)
	if err != nil {
		return fmt.Errorf("Run: %w", err)
	}
	if strings.TrimSpace(res.Stdout) != "contract-ok" || res.ExitCode != 3 {
		return fmt.Errorf("got stdout=%q exit=%d, want contract-ok/3", res.Stdout, res.ExitCode)
	}
	return nil
}

func checkStderr(t *testing.T, h Harness) error {
	b := h.New(t)
	sb, err := create(t, b, h.spec("owner-a", uniqueName("stderr")))
	if err != nil {
		return err
	}
	args := []string{"sh", "-c", "echo out; echo err >&2"}
	if !b.Features().Has(sandbox.FeatureStderr) {
		_, err := sb.Exec(context.Background(), sandbox.ProcessSpec{Args: args, Env: h.env(), Stderr: &strings.Builder{}})
		if !errors.Is(err, sandbox.ErrUnsupported) {
			return fmt.Errorf("backend without %s must reject a separate stderr, got %v", sandbox.FeatureStderr, err)
		}
		return nil
	}
	res, err := sandbox.Run(context.Background(), sb, sandbox.ProcessSpec{Args: args, Env: h.env()}, sandbox.RunOptions{})
	if err != nil {
		return fmt.Errorf("Run: %w", err)
	}
	if strings.TrimSpace(res.Stdout) != "out" || strings.TrimSpace(res.Stderr) != "err" {
		return fmt.Errorf("stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	return nil
}

func checkUnsupported(t *testing.T, h Harness) error {
	b := h.New(t)
	for _, f := range AllFeatures.Items() {
		s := h.spec("owner-a", uniqueName("unsup"))
		if b.Features().Has(f) || !applyFeature(&s, f) {
			continue
		}
		sb, err := b.Create(context.Background(), s)
		if sb != nil {
			_ = sb.Remove(context.Background())
		}
		var ue *sandbox.UnsupportedError
		if !errors.As(err, &ue) || !strings.Contains(err.Error(), string(f)) {
			return fmt.Errorf("spec using unsupported %s must be rejected naming it, got %v", f, err)
		}
		return nil
	}
	return fmt.Errorf("%w: backend supports every spec feature", errSkip)
}

// featureEdits make a spec use one feature each.
var featureEdits = map[sandbox.Feature]func(*sandbox.Spec){
	sandbox.FeatureRootFSDir:    func(s *sandbox.Spec) { s.RootFS.Dir = "/nonexistent-rootfs" },
	sandbox.FeatureReadOnlyRoot: func(s *sandbox.Spec) { s.RootFS.ReadOnly = true },
	sandbox.FeatureInit:         func(s *sandbox.Spec) { s.Init = []string{"sleep", "1"} },
	sandbox.FeatureMounts: func(s *sandbox.Spec) {
		s.Mounts = append(s.Mounts, sandbox.Mount{Source: "/tmp", Target: "/mnt"})
	},
	sandbox.FeatureReadOnlyMounts: func(s *sandbox.Spec) {
		s.Mounts = append(s.Mounts, sandbox.Mount{Source: "/tmp", Target: "/mnt", ReadOnly: true})
	},
	sandbox.FeatureMountsReceive: func(s *sandbox.Spec) {
		s.Mounts = append(s.Mounts, sandbox.Mount{Source: "/tmp", Target: "/mnt", Receive: true})
	},
	sandbox.FeatureNetworkHost:   func(s *sandbox.Spec) { s.Network = sandbox.NetworkHost },
	sandbox.FeatureLimitCPU:      func(s *sandbox.Spec) { s.Limits.CPUMillis = 500 },
	sandbox.FeatureLimitMemory:   func(s *sandbox.Spec) { s.Limits.MemoryBytes = 64 << 20 },
	sandbox.FeatureLimitPids:     func(s *sandbox.Spec) { s.Limits.Pids = 64 },
	sandbox.FeatureLimitFloors:   func(s *sandbox.Spec) { s.Limits.CPUShares = 512 },
	sandbox.FeatureLimitParent:   func(s *sandbox.Spec) { s.Limits.Parent = "sandbox-contract.slice" },
	sandbox.FeatureLimitIO:       func(s *sandbox.Spec) { s.Limits.IO = sandbox.IOLimits{Device: "8:0", ReadBps: 1 << 20} },
	sandbox.FeatureTmpfs:         func(s *sandbox.Spec) { s.FS.TmpBytes = 16 << 20 },
	sandbox.FeatureShm:           func(s *sandbox.Spec) { s.FS.ShmBytes = 16 << 20 },
	sandbox.FeatureReadOnlyPaths: func(s *sandbox.Spec) { s.FS.ReadOnlyPaths = []string{"/etc"} },
	sandbox.FeatureIDMap:         func(s *sandbox.Spec) { s.UIDMap = []sandbox.IDMapping{{HostID: 100000, Size: 1}} },
	sandbox.FeatureLabels:        func(s *sandbox.Spec) { s.Labels = map[string]string{"k": "v"} },
	sandbox.FeatureImage:         func(s *sandbox.Spec) { s.Image = "contract-image:1" },
	sandbox.FeatureImageAuth: func(s *sandbox.Spec) {
		s.Image, s.ImageAuth = "contract-image:1", sandbox.RegistryAuth{Username: "u", Password: "p"}
	},
	sandbox.FeatureNetworkNamed: func(s *sandbox.Spec) { s.Network = "contract-net" },
	sandbox.FeatureDNS:          func(s *sandbox.Spec) { s.DNS = []string{"192.0.2.53"} },
	sandbox.FeatureKeep:         func(s *sandbox.Spec) { s.Keep.Key = "contract" },
	sandbox.FeatureImageInit:    func(s *sandbox.Spec) { s.Init, s.ImageInit = nil, true },
	sandbox.FeatureNetworkShare: func(s *sandbox.Spec) { s.ShareNetwork = "contract-peer" },
	sandbox.FeatureHosts:        func(s *sandbox.Spec) { s.Hosts = []sandbox.HostEntry{{Name: "contract", Addr: "127.0.0.1"}} },
}

// applyFeature makes s use feature f; false if f is not a Spec feature.
func applyFeature(s *sandbox.Spec, f sandbox.Feature) bool {
	e, ok := featureEdits[f]
	if ok {
		e(s)
	}
	return ok
}

func checkInvalid(t *testing.T, h Harness) error {
	b := h.New(t)
	sb, err := b.Create(context.Background(), h.spec("", "bad/name"))
	if sb != nil {
		_ = sb.Remove(context.Background())
	}
	if !errors.Is(err, sandbox.ErrInvalidSpec) {
		return fmt.Errorf("invalid spec must be rejected with ErrInvalidSpec, got %v", err)
	}
	return nil
}

func checkRemove(t *testing.T, h Harness) error {
	b := h.New(t)
	sb, err := create(t, b, h.spec("owner-a", uniqueName("rm")))
	if err != nil {
		return err
	}
	ctx := context.Background()
	if err := sb.Remove(ctx); err != nil {
		return fmt.Errorf("Remove: %w", err)
	}
	if err := sb.Remove(ctx); err != nil {
		return fmt.Errorf("second Remove must be a no-op, got %w", err)
	}
	if _, err := sb.Exec(ctx, sandbox.ProcessSpec{Args: []string{"true"}, Env: h.env()}); err == nil {
		return errors.New("Exec after Remove must fail")
	}
	return nil
}

func checkInventory(t *testing.T, h Harness) error {
	b := h.New(t)
	mine, err := create(t, b, h.spec("owner-a", uniqueName("inv")))
	if err != nil {
		return err
	}
	other, err := create(t, b, h.spec("owner-b", uniqueName("inv")))
	if err != nil {
		return err
	}
	if h.Restart != nil {
		b = h.Restart(t, b)
	}
	return checkAdoption(b, mine.ID(), other.ID())
}

func checkAdoption(inv sandbox.Inventory, mine, other string) error {
	ctx := context.Background()
	infos, err := inv.List(ctx, "owner-a")
	if err != nil {
		return fmt.Errorf("List: %w", err)
	}
	if !hasID(infos, mine) || hasID(infos, other) {
		return fmt.Errorf("List(owner-a) = %+v: must hold %s and not %s", infos, mine, other)
	}
	if heldID(infos, mine) {
		return fmt.Errorf("List: %s, made by this process, must not be Held", mine)
	}
	if _, err := inv.Adopt(ctx, other, "owner-a"); !errors.Is(err, sandbox.ErrForeign) {
		return fmt.Errorf("Adopt of a foreign sandbox must fail with ErrForeign, got %v", err)
	}
	if _, err := inv.Adopt(ctx, "no-such-sandbox", "owner-a"); !errors.Is(err, sandbox.ErrNotFound) {
		return fmt.Errorf("Adopt of a missing sandbox must fail with ErrNotFound, got %v", err)
	}
	adopted, err := inv.Adopt(ctx, mine, "owner-a")
	if err != nil || adopted.ID() != mine {
		return fmt.Errorf("Adopt(own) = %v, %v", adopted, err)
	}
	return nil
}

func heldID(infos []sandbox.Info, id string) bool {
	for _, i := range infos {
		if i.ID == id && i.Held {
			return true
		}
	}
	return false
}

func hasID(infos []sandbox.Info, id string) bool {
	for _, i := range infos {
		if i.ID == id {
			return true
		}
	}
	return false
}
