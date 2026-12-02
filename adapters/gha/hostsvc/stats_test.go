package hostsvc

import (
	"net/http"
	"testing"
)

func TestDNSStats(t *testing.T) {
	s := &service{reply: `{"up":true,"startTime":1762860000,"listening":"10.213.0.1:53","clients":3,"cacheEntries":12,` +
		`"dropped":{"overload":3},"profiles":[{"profile":"root","scaleSet":"acme","driver":"github","cacheHits":7,` +
		`"queries":[{"qtype":"A","rcode":"NOERROR","n":9}],"durations":[{"source":"cache","sum":0.002,"count":7,"buckets":[3,7]}]}],` +
		`"upstreams":[{"server":"1.1.1.1:53","results":{"ok":3},"durSum":0.03,"durCount":3,"buckets":[0,1,3]}]}`}
	c := NewDNSControl(serve(t, s))
	got, err := c.Stats(bg)
	if err != nil {
		t.Fatal(err)
	}
	if !got.Up || got.Listening != "10.213.0.1:53" || got.Clients != 3 || got.CacheEntries != 12 || got.Dropped["overload"] != 3 {
		t.Fatalf("snapshot %+v", got)
	}
	p := got.Profiles[0]
	if p.Profile != "root" || p.ScaleSet != "acme" || p.CacheHits != 7 || p.Queries[0].N != 9 || p.Durations[0].Buckets[1] != 7 {
		t.Fatalf("profile %+v", p)
	}
	if u := got.Upstreams[0]; u.Server != "1.1.1.1:53" || u.Results["ok"] != 3 || u.DurCount != 3 {
		t.Fatalf("upstream %+v", u)
	}
	if calls := s.seen(); len(calls) != 1 || calls[0].method != "GET" || calls[0].path != "/stats" {
		t.Fatalf("calls %+v", calls)
	}
}

func TestCacheStats(t *testing.T) {
	s := &service{reply: `{"blobHits":7,"evicted:ttl":2}`}
	c := NewCacheClient(serve(t, s))
	m, err := c.Stats(bg)
	if err != nil || m["blobHits"] != 7 || m["evicted:ttl"] != 2 {
		t.Fatalf("stats %v %v", m, err)
	}
	s.status = http.StatusInternalServerError
	if _, err := c.Stats(bg); err == nil {
		t.Fatal("500: want error")
	}
	if _, err := NewCacheClient("/nonexistent/x.sock").Stats(bg); err == nil {
		t.Fatal("no socket: want error")
	}
	if err := c.s.get(bg, "/\x7f", nil); err == nil {
		t.Fatal("bad url: want error")
	}
}
