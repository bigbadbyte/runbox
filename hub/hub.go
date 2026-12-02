package hub

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox"
)

// Config is the host configuration. Profiles and clients belong to the
// host operator, not to frontends.
type Config struct {
	Registry *sandbox.Registry
	Profiles map[string]Profile
	Clients  map[string]Client
	// Admission books resources; nil = an unlimited Ledger.
	Admission Admission
	// RetryAfter is the hint on quota refusals; 0 = DefaultRetryAfter.
	RetryAfter time.Duration
	// StopGrace is how long a sandbox's processes get between SIGTERM and
	// SIGKILL on removal; 0 = immediate.
	StopGrace time.Duration
	// SweepEvery is how often lifetimes are checked; 0 = DefaultSweepEvery.
	SweepEvery time.Duration
	// RemoveRetry is the first wait before a failed removal is retried
	// (doubling per attempt, at most 5m); 0 = DefaultRemoveRetry.
	RemoveRetry time.Duration
	// Now is the clock; nil = time.Now. Tests set it.
	Now func() time.Time
}

// DefaultSweepEvery is the lifetime check interval when none is set.
const DefaultSweepEvery = time.Second

// DefaultRemoveRetry is the first retry delay of a failed removal.
const DefaultRemoveRetry = 10 * time.Second

// Hub is the in-process Service.
type Hub struct {
	cfg     Config
	cfgMu   sync.RWMutex // guards cfg.Profiles and cfg.Clients (reconfig.go)
	adm     Admission
	now     func() time.Time
	mu      sync.Mutex
	box     map[string]*entry // client + "/" + handle
	subs    map[string]map[chan Event]struct{}
	ctx     context.Context // cancelled by Close
	cancel  context.CancelFunc
	done    sync.WaitGroup
	shut    bool
	running bool // Run was called
}

var _ Service = (*Hub)(nil)

// entry is one sandbox the hub tracks.
type entry struct {
	client   string
	handle   Handle
	sb       sandbox.Sandbox // nil while creating
	res      Resolved
	state    State
	created  time.Time
	lastUsed time.Time
	active   int // execs in flight; an active sandbox is never idle
	// Removal (state removing): why, whether an attempt runs, the retry.
	goneKind   EventKind
	goneDetail string
	inFlight   bool
	attempts   int
	retryAt    time.Time
}

func (e *entry) key() string { return e.client + "/" + string(e.handle) }

// New checks cfg and returns a hub. Call Start to adopt what survived a
// restart and to begin enforcing lifetimes.
func New(cfg Config) (*Hub, error) {
	if err := cfg.check(); err != nil {
		return nil, err
	}
	h := &Hub{cfg: cloneConfig(cfg), adm: cfg.Admission, now: cfg.Now, box: map[string]*entry{}, subs: map[string]map[chan Event]struct{}{}}
	if h.adm == nil {
		h.adm = &Ledger{}
	}
	if h.now == nil {
		h.now = time.Now
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	return h, nil
}

func (c Config) check() error {
	if c.Registry == nil {
		return fmt.Errorf("%w: hub config: registry is required", sandbox.ErrInvalidSpec)
	}
	var v violations
	for name, p := range c.Profiles {
		p.check(name, c.Registry, &v)
	}
	owners := map[string]string{}
	for name, cl := range c.Clients {
		cl.check(name, c.Profiles, owners, &v)
	}
	if len(v) > 0 {
		return fmt.Errorf("%w: hub config: %v", sandbox.ErrInvalidSpec, []string(v))
	}
	return nil
}

func (cl Client) check(name string, profiles map[string]Profile, owners map[string]string, v *violations) {
	if cl.Owner == "" {
		v.add("client %q: owner is required", name)
	} else if other, dup := owners[cl.Owner]; dup {
		v.add("clients %q and %q share owner %q", other, name, cl.Owner)
	} else {
		owners[cl.Owner] = name
	}
	for _, p := range cl.Profiles {
		if _, ok := profiles[p]; !ok {
			v.add("client %q: profile %q is not defined", name, p)
		}
	}
}

// client returns the configured client.
func (h *Hub) client(name string) (Client, error) {
	h.cfgMu.RLock()
	c, ok := h.cfg.Clients[name]
	h.cfgMu.RUnlock()
	if !ok {
		return Client{}, fmt.Errorf("%w: %q", ErrUnknownClient, name)
	}
	return c, nil
}

// profileFor returns the profile if client may use it.
func (h *Hub) profileFor(c Client, name string) (Profile, error) {
	p, ok := h.profile(name)
	if !ok || !contains(c.Profiles, name) {
		return Profile{}, fmt.Errorf("%w: %q", ErrProfileDenied, name)
	}
	return p, nil
}

// lookup returns the client's running sandbox h.
func (h *Hub) lookup(client string, hd Handle) (*entry, error) {
	return h.find(client, hd, StateRunning)
}

// find returns the client's sandbox h if it is in one of states.
func (h *Hub) find(client string, hd Handle, states ...State) (*entry, error) {
	if _, err := h.client(client); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.box[client+"/"+string(hd)]
	if !ok || !slices.Contains(states, e.state) {
		return nil, fmt.Errorf("%w: %s", sandbox.ErrNotFound, hd)
	}
	return e, nil
}

// remove removes e's sandbox; then it takes e out of the hub, frees its
// booking and, if kind is set, tells the client. A failed removal keeps e
// (state removing, its slot still booked) for Sweep to retry, and sends
// EventRemoveFailed; the first kind and detail are kept for the retry.
func (h *Hub) remove(ctx context.Context, e *entry, kind EventKind, detail string) error {
	h.mu.Lock()
	if h.box[e.key()] != e {
		h.mu.Unlock()
		return nil // someone else removed it
	}
	if e.inFlight {
		h.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrRemoving, e.handle)
	}
	if e.state != StateRemoving {
		e.state, e.goneKind, e.goneDetail = StateRemoving, kind, detail
	}
	e.inFlight = true
	kind, detail = e.goneKind, e.goneDetail
	h.mu.Unlock()
	err := removeSandbox(ctx, e.sb, h.stopGrace(e.res.Profile))
	h.mu.Lock()
	e.inFlight = false
	if err != nil {
		e.attempts++
		e.retryAt = h.now().Add(min(h.removeRetry()<<min(e.attempts-1, 5), maxRemoveRetry))
	} else {
		delete(h.box, e.key())
	}
	h.mu.Unlock()
	if err != nil {
		h.emit(e.client, Event{Kind: EventRemoveFailed, Handle: e.handle, At: h.now(), Detail: removeFailed(kind, detail, err)})
		return err
	}
	h.adm.Release(e.key())
	if kind != "" {
		h.emit(e.client, Event{Kind: kind, Handle: e.handle, At: h.now(), Detail: detail})
	}
	return nil
}

// removeFailed describes a failed removal and why it was removed.
func removeFailed(kind EventKind, detail string, err error) string {
	why := string(kind)
	if detail != "" {
		why += ": " + detail
	}
	if why == "" {
		return "remove failed: " + err.Error()
	}
	return why + "; remove failed: " + err.Error()
}

// maxRemoveRetry caps the backoff between removal attempts.
const maxRemoveRetry = 5 * time.Minute

func (h *Hub) removeRetry() time.Duration {
	if h.cfg.RemoveRetry > 0 {
		return h.cfg.RemoveRetry
	}
	return DefaultRemoveRetry
}

// stopGrace is profile's StopGrace, else the hub's.
func (h *Hub) stopGrace(profile string) time.Duration {
	if p, _ := h.profile(profile); p.StopGrace > 0 {
		return p.StopGrace
	}
	return h.cfg.StopGrace
}

func removeSandbox(ctx context.Context, sb sandbox.Sandbox, grace time.Duration) error {
	if grace > 0 {
		if err := sb.Stop(ctx, grace); err != nil && !errors.Is(err, sandbox.ErrRemoved) {
			return err
		}
	}
	return sb.Remove(ctx)
}

// Drain removes every sandbox the hub tracks (server shutdown in exec
// mode). Errors are joined; every sandbox is attempted.
func (h *Hub) Drain(ctx context.Context) error {
	h.mu.Lock()
	all := make([]*entry, 0, len(h.box))
	for _, e := range h.box {
		if e.state == StateRunning || e.state == StateRemoving {
			all = append(all, e)
		}
	}
	h.mu.Unlock()
	var errs []error
	for _, e := range all {
		if err := h.remove(ctx, e, "", ""); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", e.handle, err))
		}
	}
	return errors.Join(errs...)
}

// Close stops lifetime enforcement and ends every event stream. Sandboxes
// keep running (a restarted hub adopts them); call Drain first to remove
// them. Safe to call more than once.
func (h *Hub) Close() {
	h.mu.Lock()
	if h.shut {
		h.mu.Unlock()
		return
	}
	h.shut = true
	h.cancel()
	subs := h.subs
	h.subs = map[string]map[chan Event]struct{}{}
	h.mu.Unlock()
	h.done.Wait()
	for _, set := range subs {
		for ch := range set {
			close(ch)
		}
	}
}
