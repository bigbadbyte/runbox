package regcache

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// Options configures a RegistryCache.
type Options struct {
	// Registries the registry cache may contact, by name as used in image references
	// ("docker.io", "ghcr.io", "123.dkr.ecr.eu-west-1.amazonaws.com", ...).
	// Requests for any other registry are refused (no open proxy).
	Registries []string
	// Insecure registries are reached over plain http (tests, local registries).
	Insecure []string
	// UpstreamTimeout bounds manifest requests upstream (default 30s);
	// blob transfers get BlobTimeout (default 30m).
	UpstreamTimeout time.Duration
	BlobTimeout     time.Duration
	// Room, if set, is asked before storing n more bytes (cap enforcement).
	Room func(n int64) bool
	// StaleOnError serves a cached manifest when the upstream registry can't
	// be reached (transport error, timeout, 5xx; never on 401/403/404), if
	// the image is public (fetched anonymously before) or this runner pulled
	// it before, and the last successful check is within StaleMaxAge.
	StaleOnError bool
	StaleMaxAge  time.Duration
	// Tags persists tag -> digest and the public marker (required for
	// StaleOnError; nil disables it).
	Tags *Tags
	// Rules override UpstreamTimeout, StaleOnError, StaleMaxAge and caching
	// per image (rfc GHA-010); nil = the values above for every image.
	Rules *Rules
	// Transport for upstream requests (tests); nil = remote.DefaultTransport.
	Transport http.RoundTripper
	Logger    *slog.Logger
}

// RegistryCache serves the runner-facing registry API.
type RegistryCache struct {
	o        Options
	runners  *Runners
	store    *Store
	allowed  map[string]bool
	insecure map[string]bool
	log      *slog.Logger
	stats    Stats
}

// Stats are cumulative counters (exported as metrics by the caller).
type Stats struct {
	ManifestHits, ManifestMisses  atomic.Int64
	BlobHits, BlobMisses          atomic.Int64
	BytesFromCache, BytesUpstream atomic.Int64
	Refused, UnknownRunner        atomic.Int64
	StaleServed                   atomic.Int64 // cached manifests served during an upstream outage
	UpstreamHEAD, UpstreamGET     atomic.Int64
	NotStored                     atomic.Int64 // streamed but not cached (full, mismatch)
	Evicted, EvictedBytes         atomic.Int64 // removed by the sweeper

	mu          sync.Mutex
	evictedBy   map[string][2]int64 // reason -> {objects, bytes}
	ruleBytes   map[string]int64    // rule -> bytes held (last sweep)
	pinnedBytes int64
}

// RecordSweep adds a sweep's evictions and the current per-rule usage.
func (s *Stats) RecordSweep(r SweepResult, byRule map[string]int64, pinned int64) {
	s.Evicted.Add(int64(r.Removed))
	s.EvictedBytes.Add(r.Freed)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.evictedBy == nil {
		s.evictedBy = map[string][2]int64{}
	}
	for reason, b := range r.ByReason {
		v := s.evictedBy[reason]
		v[0] += int64(r.CountByReason[reason])
		v[1] += b
		s.evictedBy[reason] = v
	}
	s.ruleBytes = byRule
	s.pinnedBytes = pinned
}

// Labeled returns the per-reason and per-rule numbers as flat keys for
// /stats: "evicted:<reason>", "evictedBytes:<reason>", "ruleBytes:<rule>".
func (s *Stats) Labeled() (map[string]int64, int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]int64{}
	for reason, v := range s.evictedBy {
		out["evicted:"+reason] = v[0]
		out["evictedBytes:"+reason] = v[1]
	}
	for rule, b := range s.ruleBytes {
		out["ruleBytes:"+rule] = b
	}
	return out, s.pinnedBytes
}

// New creates a RegistryCache.
func New(o Options, runners *Runners, store *Store) *RegistryCache {
	if o.UpstreamTimeout <= 0 {
		o.UpstreamTimeout = 30 * time.Second
	}
	if o.BlobTimeout <= 0 {
		o.BlobTimeout = 30 * time.Minute
	}
	if o.StaleMaxAge <= 0 {
		o.StaleMaxAge = 7 * 24 * time.Hour
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Transport == nil {
		o.Transport = remote.DefaultTransport
	}
	g := &RegistryCache{o: o, runners: runners, store: store, allowed: map[string]bool{}, insecure: map[string]bool{}, log: o.Logger}
	for _, r := range o.Registries {
		g.allowed[NormRegistry(r)] = true
	}
	for _, r := range o.Insecure {
		g.insecure[NormRegistry(r)] = true
	}
	return g
}

// Stats returns the registry cache's counters.
func (g *RegistryCache) Stats() *Stats { return &g.stats }

var (
	reManifest = regexp.MustCompile(`^/v2/r/([A-Za-z0-9_-]{16,128})/([^/]+)/(.+)/manifests/([^/]+)$`)
	reBlob     = regexp.MustCompile(`^/v2/r/([A-Za-z0-9_-]{16,128})/([^/]+)/(.+)/blobs/(sha256:[a-f0-9]{64})$`)
	reBase     = regexp.MustCompile(`^/v2/(r/[^/]+/[^/]+/?)?$`)
	reRepo     = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	reRef      = regexp.MustCompile(`^(?:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|sha256:[a-f0-9]{64})$`)
)

// ServeHTTP implements the read-only OCI distribution API subset Docker,
// containerd and BuildKit use for pulls.
func (g *RegistryCache) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Docker-Distribution-API-Version", "registry/2.0")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeErr(w, http.StatusMethodNotAllowed, "UNSUPPORTED", "pull only")
		return
	}
	p := r.URL.Path
	switch {
	case reBase.MatchString(p):
		w.WriteHeader(http.StatusOK)
	case reManifest.MatchString(p):
		m := reManifest.FindStringSubmatch(p)
		g.manifest(w, r, m[1], m[2], m[3], m[4])
	case reBlob.MatchString(p):
		m := reBlob.FindStringSubmatch(p)
		g.blob(w, r, m[1], m[2], m[3], m[4])
	default:
		writeErr(w, http.StatusNotFound, "NAME_UNKNOWN", "not found")
	}
}

// check validates token, registry and repository. Returns the normalized
// registry or writes an error.
func (g *RegistryCache) check(w http.ResponseWriter, token, reg, repo string) (string, bool) {
	if !g.runners.Known(token) {
		g.stats.UnknownRunner.Add(1)
		writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "unknown runner")
		return "", false
	}
	reg = NormRegistry(reg)
	if !g.allowed[reg] {
		writeErr(w, http.StatusNotFound, "NAME_UNKNOWN", "registry not served by this registry cache")
		return "", false
	}
	if !reRepo.MatchString(repo) {
		writeErr(w, http.StatusBadRequest, "NAME_INVALID", "bad repository name")
		return "", false
	}
	return reg, true
}

func (g *RegistryCache) repoRef(reg, repo string) (name.Repository, error) {
	opts := []name.Option{name.StrictValidation}
	if g.insecure[reg] {
		opts = append(opts, name.Insecure)
	}
	host := reg
	if reg == "docker.io" {
		host = name.DefaultRegistry // index.docker.io
	}
	return name.NewRepository(host+"/"+repo, opts...)
}

func (g *RegistryCache) remoteOpts(ctx context.Context, auth authn.Authenticator) []remote.Option {
	return []remote.Option{remote.WithAuth(auth), remote.WithContext(ctx), remote.WithTransport(g.o.Transport)}
}

func upstreamStatus(err error) int {
	var te *transport.Error
	if errors.As(err, &te) && te.StatusCode != 0 {
		return te.StatusCode
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func (g *RegistryCache) manifest(w http.ResponseWriter, r *http.Request, token, reg, repo, ref string) {
	reg, ok := g.check(w, token, reg, repo)
	if !ok {
		return
	}
	if !reRef.MatchString(ref) {
		writeErr(w, http.StatusBadRequest, "MANIFEST_INVALID", "bad reference")
		return
	}
	rr, err := g.repoRef(reg, repo)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "NAME_INVALID", err.Error())
		return
	}
	key := grantKey(reg, repo)
	set := g.settings(key)
	ctx, cancel := context.WithTimeout(r.Context(), set.UpstreamTimeout)
	defer cancel()
	auth, anonymous := g.runners.auth(token, reg)
	var mref name.Reference = rr.Tag(ref)
	if strings.HasPrefix(ref, "sha256:") {
		mref = rr.Digest(ref)
	}
	// The access decision: upstream, as this runner. Never from cache alone,
	// except during an upstream outage for images known to be public or
	// already pulled by this runner (stale-on-error).
	g.stats.UpstreamHEAD.Add(1)
	desc, err := remote.Head(mref, g.remoteOpts(ctx, auth)...)
	var dg string
	stale := false
	if err != nil {
		code := upstreamStatus(err)
		if d, ok := g.staleDigest(set, token, reg, repo, ref, code); ok {
			dg, stale = d, true
		} else {
			g.stats.Refused.Add(1)
			g.log.Info("manifest refused by upstream", "registry", reg, "repo", repo, "ref", ref, "status", code)
			writeErr(w, code, "DENIED", http.StatusText(code))
			return
		}
	} else {
		dg = desc.Digest.String()
		if g.o.Tags != nil {
			g.o.Tags.Resolved(reg, repo, ref, dg, anonymous)
		}
		g.runners.pulled(token, reg, repo, ref)
	}
	body, mt, cached := g.store.Manifest(dg, key)
	switch {
	case stale && !cached:
		// outage and the manifest body is gone (evicted): nothing to serve
		writeErr(w, http.StatusBadGateway, "UNAVAILABLE", "upstream unreachable and image not cached")
		return
	case stale:
		g.stats.StaleServed.Add(1)
		g.log.Warn("upstream unreachable; serving cached manifest", "registry", reg, "repo", repo, "ref", ref, "digest", dg[:19])
	}
	if cached {
		g.stats.ManifestHits.Add(1)
	} else {
		g.stats.ManifestMisses.Add(1)
		g.stats.UpstreamGET.Add(1)
		d, err := remote.Get(rr.Digest(dg), g.remoteOpts(ctx, auth)...)
		if err != nil {
			code := upstreamStatus(err)
			writeErr(w, code, "DENIED", http.StatusText(code))
			return
		}
		body, mt = d.Manifest, string(d.MediaType)
		if !set.Cache {
			g.stats.NotStored.Add(1) // cache: false for this image (rfc GHA-010)
		} else if err := g.store.PutManifest(dg, mt, key, body, g.o.Room); err != nil {
			g.stats.NotStored.Add(1)
			g.log.Warn("manifest not cached", "digest", dg[:19], "err", err)
		}
	}
	g.runners.grant(token, reg, repo, dg)
	g.runners.grant(token, reg, repo, children(body)...)
	w.Header().Set("Content-Type", mt)
	w.Header().Set("Docker-Content-Digest", dg)
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodGet {
		_, _ = w.Write(body)
	}
}

// settings returns the effective per-image settings for "<registry>/<repo>".
func (g *RegistryCache) settings(key string) Settings {
	if g.o.Rules == nil {
		return Settings{Rule: DefaultRule, StaleOnError: g.o.StaleOnError, StaleMaxAge: g.o.StaleMaxAge,
			UpstreamTimeout: g.o.UpstreamTimeout, Cache: true}
	}
	s := g.o.Rules.For(key)
	if s.UpstreamTimeout <= 0 {
		s.UpstreamTimeout = g.o.UpstreamTimeout
	}
	if s.StaleMaxAge <= 0 {
		s.StaleMaxAge = g.o.StaleMaxAge
	}
	return s
}

// staleDigest decides whether a cached manifest may be served for ref while
// upstream answered code. Only outages qualify (no answer, timeout, 5xx);
// 401/403/404 and other client errors are upstream's decision.
func (g *RegistryCache) staleDigest(set Settings, token, reg, repo, ref string, code int) (string, bool) {
	if !set.StaleOnError || g.o.Tags == nil {
		return "", false
	}
	if code < 500 && code != http.StatusGatewayTimeout && code != http.StatusBadGateway {
		return "", false
	}
	var dg string
	var checked time.Time
	if strings.HasPrefix(ref, "sha256:") {
		dg = ref
		if at, ok := g.o.Tags.Public(dg); ok {
			checked = at
		}
	} else {
		d, at, ok := g.o.Tags.Lookup(reg, repo, ref)
		if !ok {
			return "", false
		}
		dg, checked = d, at
	}
	if time.Since(checked) > set.StaleMaxAge {
		return "", false
	}
	if _, public := g.o.Tags.Public(dg); public {
		return dg, true
	}
	if g.runners.hasPulled(token, reg, repo, ref) {
		return dg, true // private, but this runner proved access earlier
	}
	return "", false
}

// children lists digests a manifest or index references.
func children(body []byte) []string {
	var m struct {
		Config struct {
			Digest string `json:"digest"`
		} `json:"config"`
		Layers []struct {
			Digest string `json:"digest"`
		} `json:"layers"`
		Manifests []struct {
			Digest string `json:"digest"`
		} `json:"manifests"`
	}
	if json.Unmarshal(body, &m) != nil {
		return nil
	}
	var out []string
	add := func(d string) {
		if reDigest.MatchString(d) {
			out = append(out, d)
		}
	}
	add(m.Config.Digest)
	for _, l := range m.Layers {
		add(l.Digest)
	}
	for _, c := range m.Manifests {
		add(c.Digest)
	}
	return out
}

func (g *RegistryCache) blob(w http.ResponseWriter, r *http.Request, token, reg, repo, dg string) {
	reg, ok := g.check(w, token, reg, repo)
	if !ok {
		return
	}
	key := grantKey(reg, repo)
	if g.runners.granted(token, reg, repo, dg) {
		if f, size, release, ok := g.store.OpenBlob(dg, key); ok {
			defer release()
			defer f.Close()
			g.stats.BlobHits.Add(1)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("Docker-Content-Digest", dg)
			w.Header().Set("Content-Length", fmt.Sprint(size))
			w.WriteHeader(http.StatusOK)
			if r.Method == http.MethodGet {
				n, _ := io.Copy(w, f)
				g.stats.BytesFromCache.Add(n)
			}
			return
		}
	}
	// Not granted or not cached: fetch upstream with THIS runner's
	// credentials; upstream's answer is the access decision.
	rr, err := g.repoRef(reg, repo)
	if err != nil {
		writeErr(w, http.StatusBadRequest, "NAME_INVALID", err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), g.o.BlobTimeout)
	defer cancel()
	auth, _ := g.runners.auth(token, reg)
	l, err := remote.Layer(rr.Digest(dg), g.remoteOpts(ctx, auth)...)
	var rc io.ReadCloser
	if err == nil {
		rc, err = l.Compressed()
	}
	if err != nil {
		code := upstreamStatus(err)
		g.stats.Refused.Add(1)
		g.log.Info("blob refused by upstream", "registry", reg, "repo", repo, "digest", dg[:19], "status", code)
		writeErr(w, code, "DENIED", http.StatusText(code))
		return
	}
	defer rc.Close()
	g.stats.BlobMisses.Add(1)
	g.stats.UpstreamGET.Add(1)
	g.runners.grant(token, reg, repo, dg)
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Docker-Content-Digest", dg)
	if size, err := l.Size(); err == nil && size > 0 {
		w.Header().Set("Content-Length", fmt.Sprint(size))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return
	}
	if !g.settings(key).Cache { // cache: false (rfc GHA-010): stream only
		n, _ := io.Copy(w, rc)
		g.stats.BytesUpstream.Add(n)
		g.stats.NotStored.Add(1)
		return
	}
	bw := g.store.NewBlobWriter(dg, key, g.o.Room)
	n, cerr := io.Copy(io.MultiWriter(w, bw), rc)
	g.stats.BytesUpstream.Add(n)
	if cerr != nil {
		bw.Abort()
		return
	}
	if err := bw.Commit(); err != nil {
		g.stats.NotStored.Add(1)
		if !errors.Is(err, ErrFull) {
			g.log.Warn("blob not cached", "digest", dg[:19], "err", err)
		}
	}
}

func writeErr(w http.ResponseWriter, code int, errCode, msg string) {
	if code == http.StatusUnauthorized {
		// Registries always challenge on 401; clients (containerd, BuildKit,
		// go-containerregistry) treat a bare 401 as a hard error instead of
		// "this mirror can't serve it" and fall back less predictably.
		w.Header().Set("WWW-Authenticate", `Basic realm="gha-scaleset registry cache"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": errCode, "message": msg}}})
}
