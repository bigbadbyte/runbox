package hub

import (
	"context"
	"fmt"
	"maps"
	"slices"

	"github.com/bigbadbyte/runbox"
)

// Reconfiguration: the host operator may change profiles and clients while
// the hub runs (a config reload). Running sandboxes keep what they were
// resolved with; the next Create, Adopt or lifetime check reads the new
// values. Every read of cfg.Profiles and cfg.Clients goes through cfgMu.

// profile returns the configured profile name.
func (h *Hub) profile(name string) (Profile, bool) {
	h.cfgMu.RLock()
	defer h.cfgMu.RUnlock()
	p, ok := h.cfg.Profiles[name]
	return p, ok
}

// clientNames are the configured clients, sorted.
func (h *Hub) clientNames() []string {
	h.cfgMu.RLock()
	defer h.cfgMu.RUnlock()
	return sortedClients(h.cfg.Clients)
}

// SetProfile adds profile name or replaces it. Sandboxes already running
// keep the values they were created (or adopted) with.
func (h *Hub) SetProfile(name string, p Profile) error {
	var v violations
	p.check(name, h.cfg.Registry, &v)
	if len(v) > 0 {
		return fmt.Errorf("%w: hub config: %v", sandbox.ErrInvalidSpec, []string(v))
	}
	h.cfgMu.Lock()
	defer h.cfgMu.Unlock()
	h.cfg.Profiles[name] = p
	return nil
}

// RemoveProfile drops profile name. A profile a client still lists can't
// be removed (remove or change the client first).
func (h *Hub) RemoveProfile(name string) error {
	h.cfgMu.Lock()
	defer h.cfgMu.Unlock()
	for _, c := range sortedClients(h.cfg.Clients) {
		if contains(h.cfg.Clients[c].Profiles, name) {
			return fmt.Errorf("%w: profile %q: client %q uses it", ErrInUse, name, c)
		}
	}
	delete(h.cfg.Profiles, name)
	return nil
}

// SetClient adds client name or replaces it. Its profiles must exist and
// its owner must not be another client's.
func (h *Hub) SetClient(name string, c Client) error {
	h.cfgMu.Lock()
	defer h.cfgMu.Unlock()
	owners := map[string]string{}
	for other, oc := range h.cfg.Clients {
		if other != name {
			owners[oc.Owner] = other
		}
	}
	var v violations
	c.check(name, h.cfg.Profiles, owners, &v)
	if len(v) > 0 {
		return fmt.Errorf("%w: hub config: %v", sandbox.ErrInvalidSpec, []string(v))
	}
	c.Profiles = slices.Clone(c.Profiles)
	h.cfg.Clients[name] = c
	return nil
}

// RemoveClient drops client name. A client that still has sandboxes (in
// any state) can't be removed: delete them first.
func (h *Hub) RemoveClient(name string) error {
	h.mu.Lock()
	n, _ := h.countLocked(name, "")
	h.mu.Unlock()
	if n > 0 {
		return fmt.Errorf("%w: client %q has %d sandboxes", ErrInUse, name, n)
	}
	h.cfgMu.Lock()
	defer h.cfgMu.Unlock()
	delete(h.cfg.Clients, name)
	return nil
}

// AdoptClient is Adopt for one client (one added by SetClient after
// Start): its running sandboxes are taken over, the rest reaped.
func (h *Hub) AdoptClient(ctx context.Context, client string) StartReport {
	var rep StartReport
	c, err := h.client(client)
	if err != nil {
		rep.Errors = append(rep.Errors, err)
		return rep
	}
	for _, name := range h.cfg.Registry.Names() {
		b, _ := h.cfg.Registry.Get(name)
		h.startBackend(ctx, client, c, b, &rep)
	}
	return rep
}

// cloneConfig gives the hub its own maps, so the caller's later writes
// never race with the hub's reads.
func cloneConfig(c Config) Config {
	c.Profiles = maps.Clone(c.Profiles)
	c.Clients = maps.Clone(c.Clients)
	if c.Profiles == nil {
		c.Profiles = map[string]Profile{}
	}
	if c.Clients == nil {
		c.Clients = map[string]Client{}
	}
	return c
}
