package hostsvc

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// The services' counters, read from GET /stats on their control sockets
// for the daemon's metrics segments "dns" and "registry_cache". The JSON
// shapes are gha-scaleset 0.23.0's (internal/dnsfwd.Snapshot, regcache /stats).

// DNSQueryBuckets are the forwarder's query duration histogram bounds (seconds).
var DNSQueryBuckets = []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 4}

// DNSDurBuckets are the forwarder's upstream latency histogram bounds (seconds).
var DNSDurBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2, 4}

// DNSSnapshot is the forwarder's GET /stats.
type DNSSnapshot struct {
	Up bool `json:"up"`
	DNSServiceSnapshot
	DNSTrafficSnapshot
	DNSCacheSnapshot
	Profiles  []DNSProfileSnapshot  `json:"profiles"`
	Upstreams []DNSUpstreamSnapshot `json:"upstreams"`
}

// DNSServiceSnapshot: the forwarder's state (start, address, upstreams).
type DNSServiceSnapshot struct {
	StartTime        float64  `json:"startTime"` // unix seconds
	Listening        string   `json:"listening"` // "" = not bound
	UpstreamSet      []string `json:"upstreamSet"`
	UpstreamChanges  int64    `json:"upstreamChanges"`
	UpstreamInflight int64    `json:"upstreamInflight"`
}

// DNSTrafficSnapshot: who asked and what could not be answered normally.
type DNSTrafficSnapshot struct {
	Clients        int              `json:"clients"`
	SilentClients  int              `json:"silentClients"`
	RefusedSource  int64            `json:"refusedSource"`
	UnknownClients int64            `json:"unknownClients"`
	Coalesced      int64            `json:"coalesced"`
	TCPQueries     int64            `json:"tcpQueries"`
	Truncated      int64            `json:"truncated"`
	Dropped        map[string]int64 `json:"dropped"`
}

// DNSCacheSnapshot: cache size and churn.
type DNSCacheSnapshot struct {
	CacheEntries   int   `json:"cacheEntries"`
	CacheCapacity  int   `json:"cacheCapacity"`
	CacheEvictions int64 `json:"cacheEvictions"`
}

// DNSProfileSnapshot are one runner config's counters.
type DNSProfileSnapshot struct {
	DNSClient
	CacheHits    int64             `json:"cacheHits"`
	CacheMisses  int64             `json:"cacheMisses"`
	StaleServed  int64             `json:"staleServed"`
	AAAAFiltered int64             `json:"aaaaFiltered"`
	Queries      []DNSQueryCount   `json:"queries"`
	Durations    []DNSDurationHist `json:"durations"`
}

// DNSDurationHist is the query duration histogram of one answer source.
type DNSDurationHist struct {
	Source  string  `json:"source"`
	Sum     float64 `json:"sum"`
	Count   int64   `json:"count"`
	Buckets []int64 `json:"buckets"` // cumulative, per DNSQueryBuckets
}

// DNSQueryCount is the number of queries of one type answered with one rcode.
type DNSQueryCount struct {
	QType string `json:"qtype"`
	RCode string `json:"rcode"`
	N     int64  `json:"n"`
}

// DNSUpstreamSnapshot are one upstream server's counters.
type DNSUpstreamSnapshot struct {
	Server   string           `json:"server"`
	Results  map[string]int64 `json:"results"`
	DurSum   float64          `json:"durSum"`
	DurCount int64            `json:"durCount"`
	Buckets  []int64          `json:"buckets"` // cumulative, per DNSDurBuckets
}

// Stats returns the forwarder's counters.
func (c *DNSControl) Stats(ctx context.Context) (DNSSnapshot, error) {
	var s DNSSnapshot
	return s, c.s.get(ctx, "/stats", &s)
}

// Stats returns the registry cache's counters (name -> value).
func (c *CacheClient) Stats(ctx context.Context) (map[string]int64, error) {
	var m map[string]int64
	return m, c.s.get(ctx, "/stats", &m)
}

// get decodes the JSON answer of GET path into out.
func (s sock) get(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+s.host+path, nil)
	if err != nil {
		return err
	}
	resp, err := s.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("%s GET %s: %d", s.what, path, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
