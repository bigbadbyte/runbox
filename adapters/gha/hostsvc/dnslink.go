package hostsvc

import (
	"context"
	"log/slog"
	"net/netip"
	"sync"
	"time"
)

// DNSSyncer is the part of DNSControl the link uses.
type DNSSyncer interface {
	Sync(ctx context.Context, all map[netip.Addr]DNSClient) error
}

// DNSLink keeps the forwarder's runner set equal to the adapter's runners
// (gha-scaleset dnsLink, rfc GHA-018): their IPs with this scale set's
// labels and AAAA policy. It re-syncs on Kick and every SyncEvery.
type DNSLink struct {
	C      DNSSyncer
	Client DNSClient
	// IDs lists the runner sandboxes' container ids.
	IDs func(ctx context.Context) ([]string, error)
	// Addr returns a container's address on the runner network.
	Addr func(ctx context.Context, id string) (netip.Addr, error)
	Log  *slog.Logger

	mu   sync.Mutex
	ips  map[string]netip.Addr // container id -> address
	kick chan struct{}
}

// SyncEvery is how often the link and the cache tokens re-sync.
var SyncEvery = 30 * time.Second

// Kick asks for a re-sync soon; it never blocks.
func (l *DNSLink) Kick() {
	select {
	case l.kicks() <- struct{}{}:
	default:
	}
}

func (l *DNSLink) kicks() chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kick == nil {
		l.kick = make(chan struct{}, 1)
	}
	return l.kick
}

// SyncOnce pushes the current runner set. A runner whose address can't be
// read yet is left out until the next round (its queries still get answers).
func (l *DNSLink) SyncOnce(ctx context.Context) error {
	ids, err := l.IDs(ctx)
	if err != nil {
		return err
	}
	l.mu.Lock()
	known := l.ips
	l.mu.Unlock()
	ips := make(map[string]netip.Addr, len(ids))
	all := make(map[netip.Addr]DNSClient, len(ids))
	for _, id := range ids {
		ip, ok := known[id]
		if !ok {
			if ip, err = l.Addr(ctx, id); err != nil {
				l.Log.Debug("runner address unknown; registered at the next sync", "container", id, "err", err)
				continue
			}
		}
		ips[id] = ip
		all[ip] = l.Client
	}
	l.mu.Lock()
	l.ips = ips
	l.mu.Unlock()
	return l.C.Sync(ctx, all)
}

// Run syncs until ctx ends, logging only when the forwarder goes away or
// comes back.
func (l *DNSLink) Run(ctx context.Context) {
	Loop{
		Every: SyncEvery, Kick: l.kicks(),
		Down: func(err error) {
			l.Log.Warn("DNS forwarder unreachable; runners resolve through the fallback (runner.dns.fallback) until it is back", "err", err)
		},
		Up: func() { l.Log.Info("DNS forwarder reachable again; runner addresses re-synced") },
	}.Run(ctx, l.SyncOnce)
}
