package dnsfwd

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// qtypes are the query types counted by name; the rest are "other"
// (bounded label cardinality).
var qtypes = map[dnsmessage.Type]string{
	dnsmessage.TypeA: "A", dnsmessage.TypeAAAA: "AAAA", dnsmessage.TypeCNAME: "CNAME",
	dnsmessage.TypeHTTPS: "HTTPS", dnsmessage.TypeMX: "MX", dnsmessage.TypePTR: "PTR",
	dnsmessage.TypeSRV: "SRV", dnsmessage.TypeTXT: "TXT", dnsmessage.TypeSVCB: "SVCB",
}

var rcodes = map[dnsmessage.RCode]string{
	dnsmessage.RCodeSuccess: "NOERROR", dnsmessage.RCodeNameError: "NXDOMAIN", dnsmessage.RCodeServerFailure: "SERVFAIL",
	dnsmessage.RCodeRefused: "REFUSED", dnsmessage.RCodeFormatError: "FORMERR", dnsmessage.RCodeNotImplemented: "NOTIMP",
}

func qtypeName(t dnsmessage.Type) string {
	if n, ok := qtypes[t]; ok {
		return n
	}
	return "other"
}

func rcodeName(c dnsmessage.RCode) string {
	if n, ok := rcodes[c]; ok {
		return n
	}
	return "other"
}

// profileStats are the counters of one runner config.
type profileStats struct {
	hits, misses, stale, aaaaFiltered atomic.Int64

	mu      sync.Mutex
	queries map[[2]string]int64 // {qtype, rcode}
}

// upstreamStats are the counters of one upstream server.
type upstreamStats struct {
	mu      sync.Mutex
	results map[string]int64
	durSum  float64 // seconds, successful attempts
	durN    int64
	buckets []int64 // cumulative counts per durBuckets
}

// DurBuckets are the upstream latency histogram bounds (seconds).
var DurBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 4}

// Stats are the forwarder's counters, exported on the control socket.
type Stats struct {
	refusedSource, unknownClients, coalesced atomic.Int64

	mu        sync.Mutex
	profiles  map[Client]*profileStats // key: Client with AAAA cleared
	upstreams map[string]*upstreamStats
}

// NewStats returns zeroed counters.
func NewStats() *Stats {
	return &Stats{profiles: map[Client]*profileStats{}, upstreams: map[string]*upstreamStats{}}
}

func (s *Stats) profile(cl Client) *profileStats {
	cl.AAAA = ""
	s.mu.Lock()
	defer s.mu.Unlock()
	p, ok := s.profiles[cl]
	if !ok {
		p = &profileStats{queries: map[[2]string]int64{}}
		s.profiles[cl] = p
	}
	return p
}

func (s *Stats) count(cl Client, f func(*profileStats)) { f(s.profile(cl)) }

func (s *Stats) query(cl Client, t dnsmessage.Type, rc dnsmessage.RCode) {
	p := s.profile(cl)
	p.mu.Lock()
	p.queries[[2]string{qtypeName(t), rcodeName(rc)}]++
	p.mu.Unlock()
}

// Upstream implements Observer.
func (s *Stats) Upstream(server, result string, d time.Duration) {
	s.mu.Lock()
	u, ok := s.upstreams[server]
	if !ok {
		u = &upstreamStats{results: map[string]int64{}, buckets: make([]int64, len(DurBuckets))}
		s.upstreams[server] = u
	}
	s.mu.Unlock()
	u.mu.Lock()
	defer u.mu.Unlock()
	u.results[result]++
	if result != ResultOK {
		return
	}
	sec := d.Seconds()
	u.durSum += sec
	u.durN++
	for i, b := range DurBuckets {
		if sec <= b {
			u.buckets[i]++
		}
	}
}

// Snapshot is the JSON form of Stats (control socket GET /stats).
type Snapshot struct {
	Up             bool               `json:"up"`
	CacheEntries   int                `json:"cacheEntries"`
	Clients        int                `json:"clients"`
	SilentClients  int                `json:"silentClients"` // registered > 60s, never asked
	RefusedSource  int64              `json:"refusedSource"`
	UnknownClients int64              `json:"unknownClients"`
	Coalesced      int64              `json:"coalesced"`
	Profiles       []ProfileSnapshot  `json:"profiles"`
	Upstreams      []UpstreamSnapshot `json:"upstreams"`
}

// ProfileSnapshot are one runner config's counters.
type ProfileSnapshot struct {
	Client
	CacheHits    int64        `json:"cacheHits"`
	CacheMisses  int64        `json:"cacheMisses"`
	StaleServed  int64        `json:"staleServed"`
	AAAAFiltered int64        `json:"aaaaFiltered"`
	Queries      []QueryCount `json:"queries"`
}

// QueryCount is the number of queries of one type answered with one rcode.
type QueryCount struct {
	QType string `json:"qtype"`
	RCode string `json:"rcode"`
	N     int64  `json:"n"`
}

// UpstreamSnapshot are one upstream server's counters.
type UpstreamSnapshot struct {
	Server   string           `json:"server"`
	Results  map[string]int64 `json:"results"`
	DurSum   float64          `json:"durSum"`
	DurCount int64            `json:"durCount"`
	Buckets  []int64          `json:"buckets"` // cumulative, per DurBuckets
}

// Snapshot copies the counters (sorted, for stable output).
func (s *Stats) Snapshot() Snapshot {
	out := Snapshot{Up: true, RefusedSource: s.refusedSource.Load(), UnknownClients: s.unknownClients.Load(), Coalesced: s.coalesced.Load()}
	s.mu.Lock()
	defer s.mu.Unlock()
	for cl, p := range s.profiles {
		ps := ProfileSnapshot{Client: cl, CacheHits: p.hits.Load(), CacheMisses: p.misses.Load(),
			StaleServed: p.stale.Load(), AAAAFiltered: p.aaaaFiltered.Load()}
		p.mu.Lock()
		for k, n := range p.queries {
			ps.Queries = append(ps.Queries, QueryCount{QType: k[0], RCode: k[1], N: n})
		}
		p.mu.Unlock()
		sort.Slice(ps.Queries, func(i, j int) bool {
			return ps.Queries[i].QType+ps.Queries[i].RCode < ps.Queries[j].QType+ps.Queries[j].RCode
		})
		out.Profiles = append(out.Profiles, ps)
	}
	sort.Slice(out.Profiles, func(i, j int) bool { return out.Profiles[i].Profile < out.Profiles[j].Profile })
	for name, u := range s.upstreams {
		u.mu.Lock()
		us := UpstreamSnapshot{Server: name, Results: map[string]int64{}, DurSum: u.durSum, DurCount: u.durN, Buckets: append([]int64{}, u.buckets...)}
		for k, v := range u.results {
			us.Results[k] = v
		}
		u.mu.Unlock()
		out.Upstreams = append(out.Upstreams, us)
	}
	sort.Slice(out.Upstreams, func(i, j int) bool { return out.Upstreams[i].Server < out.Upstreams[j].Server })
	return out
}
