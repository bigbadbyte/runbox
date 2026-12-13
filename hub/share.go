package hub

import (
	"fmt"
	"slices"

	"github.com/bigbadbyte/runbox"
)

// joinNetwork checks res.NetworkOf, the client's running sandbox whose
// network res joins, and pins res to that sandbox's backend (the engine
// shares a network only on one daemon).
func (h *Hub) joinNetwork(client string, res *Resolved) error {
	if res.NetworkOf == "" {
		return nil
	}
	host, err := h.lookup(client, res.NetworkOf)
	if err != nil {
		return fmt.Errorf("start.networkOf: %w", err)
	}
	h.mu.Lock()
	backend := host.res.Backend
	h.mu.Unlock()
	if !slices.Contains(res.backends, backend) {
		return fmt.Errorf("%w: start.networkOf: %s runs on backend %q, not in %v", sandbox.ErrUnsupported, res.NetworkOf, backend, res.backends)
	}
	res.backends = []string{backend}
	return nil
}
