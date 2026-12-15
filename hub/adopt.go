package hub

import (
	"context"
	"fmt"
	"sort"

	"github.com/bigbadbyte/runbox"
)

// Profiles implements Observer.
func (h *Hub) Profiles(ctx context.Context, client string) ([]ProfileInfo, error) {
	c, err := h.client(client)
	if err != nil {
		return nil, err
	}
	out := make([]ProfileInfo, 0, len(c.Profiles))
	for _, name := range c.Profiles {
		p, _ := h.profile(name)
		info := ProfileInfo{
			Name: name, Mode: p.mode(), Require: p.Require, Backends: p.Backends,
			MaxSandboxes: p.MaxSandboxes, ClientMax: c.MaxSandboxes, Available: true,
		}
		for k := range p.Overridable.Fields {
			info.Overridable = append(info.Overridable, k)
		}
		sort.Strings(info.Overridable)
		h.mu.Lock()
		info.ClientUsed, info.Used = h.countLocked(client, name)
		h.mu.Unlock()
		if _, err := sandbox.Select(ctx, h.cfg.Registry, p.Require, p.Backends); err != nil {
			info.Available, info.Reason = false, err.Error()
		}
		out = append(out, info)
	}
	return out, nil
}

// StartReport says what Adopt found.
type StartReport struct {
	Adopted []Handle // running sandboxes taken over
	Reaped  []string // stopped or unknown sandboxes removed (backend ids)
	Held    []string // running sandboxes another live process holds, left alone (backend ids)
	Errors  []error  // per-sandbox failures; Adopt goes on past them
}

// Start is Adopt followed by Run: take over what the last run left, then
// enforce lifetimes. Call it once, before serving.
func (h *Hub) Start(ctx context.Context) StartReport {
	rep := h.Adopt(ctx)
	h.Run()
	return rep
}

// Adopt takes over what a previous run of the hub left behind. For every
// client owner and every registered backend that passes its adopt
// preflight (sandbox.AdoptPreflight: no image work) it lists
// the owner's sandboxes: running ones of a profile the client may still
// use are adopted (booked without checks, lifetimes restart now); stopped
// ones, and any the hub can't place, are removed. Sandboxes another live
// process holds (Info.Held: a second instance with the same owner) are left
// alone, stopped ones too: one it has created but not started yet is not
// running either. Its holder removes them; once it is gone they are reaped.
func (h *Hub) Adopt(ctx context.Context) StartReport {
	var rep StartReport
	for _, client := range h.clientNames() {
		r := h.AdoptClient(ctx, client)
		rep.Adopted = append(rep.Adopted, r.Adopted...)
		rep.Reaped = append(rep.Reaped, r.Reaped...)
		rep.Held = append(rep.Held, r.Held...)
		rep.Errors = append(rep.Errors, r.Errors...)
	}
	return rep
}

// Run starts lifetime enforcement (a Sweep every SweepEvery) until Close.
// Calling it again has no effect.
func (h *Hub) Run() {
	h.mu.Lock()
	again := h.running
	h.running = true
	h.mu.Unlock()
	if !again {
		h.sweepLoop()
	}
}

func (h *Hub) startBackend(ctx context.Context, client string, c Client, b sandbox.Backend, rep *StartReport) {
	if err := sandbox.AdoptPreflight(ctx, b); err != nil {
		return // can't run here, so it made nothing here
	}
	infos, err := b.List(ctx, c.Owner)
	if err != nil {
		rep.Errors = append(rep.Errors, fmt.Errorf("list %s/%s: %w", b.Name(), c.Owner, err))
		return
	}
	for _, info := range infos {
		if info.Held {
			rep.Held = append(rep.Held, info.ID)
			continue
		}
		hd, err := h.adoptOne(ctx, client, c, b, info)
		switch {
		case err != nil:
			rep.Errors = append(rep.Errors, fmt.Errorf("%s %s: %w", b.Name(), info.ID, err))
		case hd != "":
			rep.Adopted = append(rep.Adopted, hd)
		default:
			rep.Reaped = append(rep.Reaped, info.ID)
		}
	}
}

// adoptOne adopts info (returning its handle) or removes it ("" handle):
// stopped, or not placeable (unknown name, a profile the client lost, a
// backend the profile neither allows nor adopts from).
func (h *Hub) adoptOne(ctx context.Context, client string, c Client, b sandbox.Backend, info sandbox.Info) (Handle, error) {
	sb, err := b.Adopt(ctx, info.ID, c.Owner)
	if err != nil {
		return "", err
	}
	res, ok := h.placeable(c, b, info)
	if !info.Running || !ok {
		return "", sb.Remove(ctx)
	}
	now := h.now()
	e := &entry{client: client, handle: handleOf(res.Profile, res.Name), sb: sb, res: res, state: StateRunning, created: now, lastUsed: now}
	h.mu.Lock()
	if _, dup := h.box[e.key()]; dup {
		h.mu.Unlock()
		// Not removed: it may be the very sandbox already adopted.
		return "", fmt.Errorf("%w: %s found twice (backend %s); left alone", ErrExists, e.handle, b.Name())
	}
	h.box[e.key()] = e
	h.mu.Unlock()
	h.adm.Force(e.key(), Capacity{CPUs: res.Resources.CPUs, MemoryMB: res.Resources.MemoryMB, DiskMB: res.Resources.DiskMB})
	if res.Mode == ModeAgent {
		h.watch(e)
	}
	return e.handle, nil
}

// placeable rebuilds the profile defaults for an adopted sandbox. Job
// overrides are not stored by backends, so an adopted sandbox runs with
// its profile's defaults from now on.
func (h *Hub) placeable(c Client, b sandbox.Backend, info sandbox.Info) (Resolved, bool) {
	profile, name, ok := parseHandle(info.Name)
	if !ok || !contains(c.Profiles, profile) {
		return Resolved{}, false
	}
	p, _ := h.profile(profile)
	if !contains(p.Backends, b.Name()) && !contains(p.Adopts, b.Name()) {
		return Resolved{}, false
	}
	return Resolved{
		Profile: profile, Name: name, Mode: p.mode(), Backend: b.Name(), Image: p.Image,
		Resources: p.Resources, Priority: p.Priority, Idle: p.Idle, Max: p.Max,
		Labels: info.Labels, backends: p.Backends,
	}, true
}

func sortedClients(m map[string]Client) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
