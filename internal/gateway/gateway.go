package gateway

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
	"sync/atomic"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
)

// Options configures a Gateway.
type Options struct {
	// Registries the gateway may contact, by name as used in image references
	// ("docker.io", "ghcr.io", "123.dkr.ecr.eu-west-1.amazonaws.com", ...).
	// Requests for any other registry are refused (no open proxy).
	Registries []string
	// Insecure registries are reached over plain http (tests, local registries).
	Insecure []string
	// Anonymous holds optional credentials used only for runners that have
	// none for that registry (e.g. a Docker Hub account to raise limits).
	Anonymous map[string]Creds
	// UpstreamTimeout bounds manifest requests upstream (default 30s);
	// blob transfers get BlobTimeout (default 30m).
	UpstreamTimeout time.Duration
	BlobTimeout     time.Duration
	// Room, if set, is asked before storing n more bytes (cap enforcement).
	Room func(n int64) bool
	// Transport for upstream requests (tests); nil = remote.DefaultTransport.
	Transport http.RoundTripper
	Logger    *slog.Logger
}

// Gateway serves the runner-facing registry API.
type Gateway struct {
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
	UpstreamHEAD, UpstreamGET     atomic.Int64
	NotStored                     atomic.Int64 // streamed but not cached (full, mismatch)
}

// New creates a Gateway.
func New(o Options, runners *Runners, store *Store) *Gateway {
	if o.UpstreamTimeout <= 0 {
		o.UpstreamTimeout = 30 * time.Second
	}
	if o.BlobTimeout <= 0 {
		o.BlobTimeout = 30 * time.Minute
	}
	if o.Logger == nil {
		o.Logger = slog.New(slog.DiscardHandler)
	}
	if o.Transport == nil {
		o.Transport = remote.DefaultTransport
	}
	g := &Gateway{o: o, runners: runners, store: store, allowed: map[string]bool{}, insecure: map[string]bool{}, log: o.Logger}
	for _, r := range o.Registries {
		g.allowed[NormRegistry(r)] = true
	}
	for _, r := range o.Insecure {
		g.insecure[NormRegistry(r)] = true
	}
	return g
}

// Stats returns the gateway's counters.
func (g *Gateway) Stats() *Stats { return &g.stats }

var (
	reManifest = regexp.MustCompile(`^/v2/r/([A-Za-z0-9_-]{16,128})/([^/]+)/(.+)/manifests/([^/]+)$`)
	reBlob     = regexp.MustCompile(`^/v2/r/([A-Za-z0-9_-]{16,128})/([^/]+)/(.+)/blobs/(sha256:[a-f0-9]{64})$`)
	reBase     = regexp.MustCompile(`^/v2/(r/[^/]+/[^/]+/?)?$`)
	reRepo     = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*(?:/[a-z0-9]+(?:(?:[._]|__|-+)[a-z0-9]+)*)*$`)
	reRef      = regexp.MustCompile(`^(?:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}|sha256:[a-f0-9]{64})$`)
)

// ServeHTTP implements the read-only OCI distribution API subset Docker,
// containerd and BuildKit use for pulls.
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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
func (g *Gateway) check(w http.ResponseWriter, token, reg, repo string) (string, bool) {
	if !g.runners.Known(token) {
		g.stats.UnknownRunner.Add(1)
		writeErr(w, http.StatusUnauthorized, "UNAUTHORIZED", "unknown runner")
		return "", false
	}
	reg = NormRegistry(reg)
	if !g.allowed[reg] {
		writeErr(w, http.StatusNotFound, "NAME_UNKNOWN", "registry not served by this gateway")
		return "", false
	}
	if !reRepo.MatchString(repo) {
		writeErr(w, http.StatusBadRequest, "NAME_INVALID", "bad repository name")
		return "", false
	}
	return reg, true
}

func (g *Gateway) repoRef(reg, repo string) (name.Repository, error) {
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

func (g *Gateway) remoteOpts(ctx context.Context, auth authn.Authenticator) []remote.Option {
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

func (g *Gateway) manifest(w http.ResponseWriter, r *http.Request, token, reg, repo, ref string) {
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
	ctx, cancel := context.WithTimeout(r.Context(), g.o.UpstreamTimeout)
	defer cancel()
	auth := g.runners.auth(token, reg, g.o.Anonymous)
	var mref name.Reference = rr.Tag(ref)
	if strings.HasPrefix(ref, "sha256:") {
		mref = rr.Digest(ref)
	}
	// The access decision: upstream, as this runner. Never from cache alone.
	g.stats.UpstreamHEAD.Add(1)
	desc, err := remote.Head(mref, g.remoteOpts(ctx, auth)...)
	if err != nil {
		code := upstreamStatus(err)
		g.stats.Refused.Add(1)
		g.log.Info("manifest refused by upstream", "registry", reg, "repo", repo, "ref", ref, "status", code)
		writeErr(w, code, "DENIED", http.StatusText(code))
		return
	}
	dg := desc.Digest.String()
	key := grantKey(reg, repo)
	body, mt, cached := g.store.Manifest(dg, key)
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
		if err := g.store.PutManifest(dg, mt, key, body, g.o.Room); err != nil {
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

func (g *Gateway) blob(w http.ResponseWriter, r *http.Request, token, reg, repo, dg string) {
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
	auth := g.runners.auth(token, reg, g.o.Anonymous)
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
		w.Header().Set("WWW-Authenticate", `Basic realm="gha-scaleset gateway"`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"errors": []map[string]string{{"code": errCode, "message": msg}}})
}
