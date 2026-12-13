package hub

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/bigbadbyte/runbox"
)

// Create implements Lifecycle.
func (h *Hub) Create(ctx context.Context, client string, j Job) (Handle, Resolved, error) {
	c, err := h.client(client)
	if err != nil {
		return "", Resolved{}, err
	}
	p, err := h.profileFor(c, j.Profile)
	if err != nil {
		return "", Resolved{}, err
	}
	res, err := Resolve(j.Profile, p, j)
	if err != nil {
		return "", Resolved{}, err
	}
	if err := h.joinNetwork(client, &res); err != nil {
		return "", Resolved{}, err
	}
	if res.Name == "" {
		res.Name = randomName()
	}
	e, err := h.reserve(ctx, client, c, p, res)
	if err != nil {
		return "", Resolved{}, err
	}
	if err := h.start(ctx, c, p, e, privateOf(j)); err != nil {
		h.unreserve(e)
		return "", Resolved{}, err
	}
	return e.handle, e.res, nil
}

// reserve claims the handle and a quota slot (evicting the LRU idle
// sandbox if the profile allows), then books admission.
func (h *Hub) reserve(ctx context.Context, client string, c Client, p Profile, res Resolved) (*entry, error) {
	e := &entry{client: client, handle: handleOf(res.Profile, res.Name), res: res, state: StateCreating, created: h.now()}
	for {
		victim, err := h.claim(e, c, p)
		if err != nil {
			return nil, err
		}
		if victim == nil {
			break
		}
		if err := h.remove(ctx, victim, EventEvicted, "quota full: least recently used"); err != nil {
			return nil, fmt.Errorf("evict %s: %w", victim.handle, err)
		}
	}
	need := Capacity{CPUs: res.Resources.CPUs, MemoryMB: res.Resources.MemoryMB, DiskMB: res.Resources.DiskMB}
	if ref := h.adm.Admit(Request{Key: e.key(), Client: client, Profile: res.Profile, Need: need, Priority: res.Priority}); ref != nil {
		h.forget(e)
		return nil, ref
	}
	return e, nil
}

// claim inserts e if the handle is free and the quotas allow, or returns
// the sandbox to evict first, or a refusal.
func (h *Hub) claim(e *entry, c Client, p Profile) (*entry, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shut {
		return nil, ErrClosed
	}
	if _, ok := h.box[e.key()]; ok {
		return nil, fmt.Errorf("%w: %s", ErrExists, e.handle)
	}
	clientUsed, profileUsed := h.countLocked(e.client, e.res.Profile)
	var reason string
	switch {
	case c.MaxSandboxes > 0 && clientUsed >= c.MaxSandboxes:
		reason = fmt.Sprintf("client quota: %d of %d sandboxes in use", clientUsed, c.MaxSandboxes)
	case p.MaxSandboxes > 0 && profileUsed >= p.MaxSandboxes:
		reason = fmt.Sprintf("profile %q quota: %d of %d sandboxes in use", e.res.Profile, profileUsed, p.MaxSandboxes)
	default:
		h.box[e.key()] = e
		return nil, nil
	}
	if p.EvictLRU {
		if v := h.lruLocked(e.client, e.res.Profile); v != nil {
			return v, nil
		}
	}
	return nil, &Refusal{Reason: reason, RetryAfter: retryAfter(h.cfg.RetryAfter)}
}

// countLocked counts client's sandboxes and profile's sandboxes (all clients).
func (h *Hub) countLocked(client, profile string) (clientUsed, profileUsed int) {
	for _, x := range h.box {
		if x.client == client {
			clientUsed++
		}
		if x.res.Profile == profile {
			profileUsed++
		}
	}
	return clientUsed, profileUsed
}

// lruLocked returns client's least recently used idle running sandbox of
// profile, or nil.
func (h *Hub) lruLocked(client, profile string) *entry {
	var lru *entry
	for _, x := range h.box {
		if x.client != client || x.res.Profile != profile || x.state != StateRunning || x.active > 0 {
			continue
		}
		if lru == nil || x.lastUsed.Before(lru.lastUsed) {
			lru = x
		}
	}
	return lru
}

// start selects a backend, builds the spec and creates the sandbox.
func (h *Hub) start(ctx context.Context, c Client, p Profile, e *entry, priv private) error {
	b, err := sandbox.Select(ctx, h.cfg.Registry, p.Require, e.res.backends)
	if err != nil {
		return err
	}
	h.mu.Lock() // List reads e.res under the lock while this sandbox starts
	e.res.Backend = b.Name()
	res := e.res
	h.mu.Unlock()
	spec := specFor(c.Owner, p, res, priv)
	if p.Prepare != nil {
		if err := p.Prepare(ctx, res, &spec); err != nil {
			return fmt.Errorf("prepare %s: %w", e.handle, err)
		}
	}
	sb, err := b.Create(ctx, spec)
	if err != nil {
		return err
	}
	h.mu.Lock()
	e.sb, e.state, e.lastUsed = sb, StateRunning, h.now()
	h.mu.Unlock()
	if e.res.Mode == ModeAgent {
		h.watch(e)
	}
	return nil
}

// private is what a job passes to its sandbox but the hub never records,
// logs or decides on: the init's environment and the image credentials.
type private struct {
	env  map[string]string
	auth sandbox.RegistryAuth
}

func privateOf(j Job) private {
	p := private{env: j.Agent.Env}
	if a := j.Start.ImageAuth; a != nil {
		p.auth = sandbox.RegistryAuth(*a)
	}
	return p
}

// specFor builds the backend spec of one sandbox.
func specFor(owner string, p Profile, r Resolved, priv private) sandbox.Spec {
	s := sandbox.Spec{
		Owner:     owner,
		Name:      string(handleOf(r.Profile, r.Name)),
		RootFS:    p.RootFS,
		Image:     r.Image,
		ImageAuth: priv.auth,
		ImageInit: r.Service,
		Env:       envList(priv.env),
		Mounts:    slices.Concat(p.Mounts, r.Mounts),
		Network:   p.Network,
		DNS:       append([]string(nil), p.DNS...),
		Limits:    r.limits(),
		UIDMap:    p.UIDMap,
		GIDMap:    p.GIDMap,
	}
	for _, h := range r.Hosts {
		s.Hosts = append(s.Hosts, sandbox.HostEntry{Name: h.Name, Addr: h.Addr})
	}
	if r.NetworkOf != "" {
		s.ShareNetwork, s.Network, s.DNS = string(r.NetworkOf), "", nil
	}
	return s
}

func envList(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	out := make([]string, 0, len(env))
	for _, k := range sortedKeys(env) {
		out = append(out, k+"="+env[k])
	}
	return out
}

// unreserve undoes reserve after a failed start.
func (h *Hub) unreserve(e *entry) {
	h.forget(e)
	h.adm.Release(e.key())
}

func (h *Hub) forget(e *entry) {
	h.mu.Lock()
	if h.box[e.key()] == e {
		delete(h.box, e.key())
	}
	h.mu.Unlock()
}

func handleOf(profile, name string) Handle { return Handle(profile + "." + name) }

// parseHandle splits a backend sandbox name back into profile and name.
func parseHandle(s string) (profile, name string, ok bool) {
	profile, name, ok = strings.Cut(s, ".")
	return profile, name, ok && validPart(profile) && validName(name)
}

func randomName() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go 1.24+)
	return hex.EncodeToString(b)
}

// UpdateLive implements Lifecycle.
func (h *Hub) UpdateLive(_ context.Context, client string, hd Handle, j Job) error {
	if err := startFieldsSet(j); err != nil {
		return err
	}
	e, err := h.lookup(client, hd)
	if err != nil {
		return err
	}
	p, _ := h.profile(e.res.Profile)
	r := resolver{name: e.res.Profile, p: p, facts: j.Job}
	vols, labels := r.live(j.Live)
	if err := r.v.err(); err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	e.res.Volumes, e.res.Labels, e.res.Job = vols, labels, j.Job
	e.lastUsed = h.now()
	return nil
}

// startFieldsSet rejects a PUT body that sets any start-time field. The
// apiVersion and kind may be present (a whole document may be sent).
func startFieldsSet(j Job) error {
	var v violations
	check := func(name string, val any) {
		if !reflect.ValueOf(val).IsZero() {
			v.add("%s: start-time field; can't change on a running sandbox", name)
		}
	}
	check("mode", j.Mode)
	check("profile", j.Profile)
	check("name", j.Name)
	check("pool", j.Pool)
	check("agent", j.Agent)
	check("start", j.Start)
	return v.err()
}

// Delete implements Lifecycle.
// A sandbox whose removal failed is retried at once.
func (h *Hub) Delete(ctx context.Context, client string, hd Handle) error {
	e, err := h.find(client, hd, StateRunning, StateRemoving)
	if err != nil {
		return err
	}
	return h.remove(ctx, e, "", "")
}

// List implements Lifecycle.
func (h *Hub) List(_ context.Context, client string) ([]SandboxInfo, error) {
	if _, err := h.client(client); err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []SandboxInfo
	for _, e := range h.box {
		if e.client != client {
			continue
		}
		info := SandboxInfo{Handle: e.handle, State: e.state, Created: e.created, LastUsed: e.lastUsed, Resolved: e.res}
		if e.sb != nil {
			info.ID = e.sb.ID()
		}
		out = append(out, info)
	}
	sort.Slice(out, func(i, k int) bool { return out[i].Handle < out[k].Handle })
	return out, nil
}
