package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/control/sched"
)

// Runners keeps the single-use runner registrations of pools (RFC 005
// slice 5b, QUESTIONS.md Q28): a pool (token scope pools:run) registers a
// runner for each sandbox it starts; the runner's token may lease one run
// and then act only on it. MemRunners is the default; a persistent one can
// replace it.
type Runners interface {
	Auth
	// Register registers runner o.Worker of pool, which serves o.Labels
	// within o.Capacity.
	Register(pool string, o sched.Offer) (Registration, error)
	Revoke(pool, id string) error
	// Bind runs lease for runner's one lease: ok false if no run was
	// leased (it may try again); ErrForbidden once it has had its run.
	Bind(runner string, lease func() (run string, ok bool)) (bool, error)
	// List is pool's runners, by name.
	List(pool string) []RunnerInfo
	// Pools names the pools with registered runners, sorted.
	Pools() []string
}

// Registration is a runner's ID (to revoke it) and token (it is shown once).
type Registration struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// RunnerInfo is a registered runner and the run it leased ("" none yet).
type RunnerInfo struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Run  string `json:"run,omitempty"`
}

type runnerEntry struct {
	RunnerInfo
	pool  string
	offer sched.Offer
	hash  string
}

// MemRunners keeps registrations in memory: a restarted server forgets
// them, and the pool's runners that never leased fail and are replaced.
type MemRunners struct {
	mu     sync.Mutex
	byName map[string]*runnerEntry
	byHash map[string]*runnerEntry
}

// ErrRunnerExists: a runner of that name is registered already.
var ErrRunnerExists = errors.New("api: runner already registered")

func (m *MemRunners) init() {
	if m.byName == nil {
		m.byName, m.byHash = map[string]*runnerEntry{}, map[string]*runnerEntry{}
	}
}

func (m *MemRunners) Register(pool string, o sched.Offer) (Registration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.init()
	if _, dup := m.byName[o.Worker]; dup {
		return Registration{}, ErrRunnerExists
	}
	tok := RunnerTokenPrefix + randHex(32)
	e := &runnerEntry{RunnerInfo: RunnerInfo{ID: randHex(8), Name: o.Worker}, pool: pool, offer: o, hash: HashToken(tok)}
	m.byName[o.Worker], m.byHash[e.hash] = e, e
	return Registration{ID: e.ID, Token: tok}, nil
}

// RunnerTokenPrefix starts every runner token (easy to spot in a leak).
const RunnerTokenPrefix = "rbr_"

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails (crypto/rand)
	return hex.EncodeToString(b)
}

// Revoke drops a runner of pool's; unknown IDs are no error.
func (m *MemRunners) Revoke(pool, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, e := range m.byName {
		if e.ID == id && e.pool == pool {
			m.drop(e)
		}
	}
	return nil
}

func (m *MemRunners) drop(e *runnerEntry) {
	delete(m.byName, e.Name)
	delete(m.byHash, e.hash)
}

// Authenticate accepts a runner's token: a principal that can only act as
// that worker, with the pool's labels.
func (m *MemRunners) Authenticate(r *http.Request) (Principal, error) {
	tok, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.byHash[HashToken(tok)]
	if !ok || e == nil {
		return Principal{}, ErrUnauthenticated
	}
	return Principal{Name: e.Name, Scopes: []Scope{ScopeWork}, Runner: true, Labels: e.offer.Labels, Capacity: e.offer.Capacity}, nil
}

func (m *MemRunners) Bind(runner string, lease func() (string, bool)) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	e := m.byName[runner]
	if e == nil || e.Run != "" {
		return false, ErrForbidden
	}
	run, ok := lease()
	e.Run = run
	return ok, nil
}

func (m *MemRunners) Pools() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	seen := map[string]bool{}
	out := []string{}
	for _, e := range m.byName {
		if !seen[e.pool] {
			seen[e.pool] = true
			out = append(out, e.pool)
		}
	}
	sort.Strings(out)
	return out
}

func (m *MemRunners) List(pool string) []RunnerInfo {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := []RunnerInfo{}
	for _, e := range m.byName {
		if e.pool == pool {
			out = append(out, e.RunnerInfo)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

// Chain tries each Auth in turn until one knows the token.
type Chain []Auth

func (c Chain) Authenticate(r *http.Request) (Principal, error) {
	for _, a := range c {
		if p, err := a.Authenticate(r); err == nil {
			return p, nil
		}
	}
	return Principal{}, ErrUnauthenticated
}

type principalKey struct{}

// principalOf is the request's authenticated principal.
func principalOf(ctx context.Context) Principal {
	p, _ := ctx.Value(principalKey{}).(Principal)
	return p
}
