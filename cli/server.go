package cli

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/env"
	"github.com/bigbadbyte/runbox/control/kv"
	"github.com/bigbadbyte/runbox/control/logfile"
	"github.com/bigbadbyte/runbox/control/notify"
	"github.com/bigbadbyte/runbox/control/oidc"
	"github.com/bigbadbyte/runbox/control/sched"
	"github.com/bigbadbyte/runbox/control/server"
	"github.com/bigbadbyte/runbox/control/store"
	"github.com/bigbadbyte/runbox/control/trigger"
	"github.com/bigbadbyte/runbox/control/worker"
	"github.com/bigbadbyte/runbox/run/exec"
	rstore "github.com/bigbadbyte/runbox/run/store"
)

// StoreOpener opens the store of `runbox server -store <name>:<arg>`
// (add a store: register an opener). close releases it.
type StoreOpener func(ctx context.Context, arg string) (st store.Store, close func() error, err error)

var (
	storesMu sync.RWMutex
	stores   = map[string]StoreOpener{
		"memory": func(context.Context, string) (store.Store, func() error, error) {
			return store.NewMemory(), func() error { return nil }, nil
		},
	}
)

// RegisterStore adds a store by name (control/store/sqlite registers
// "sqlite" from its own module); duplicates panic.
func RegisterStore(name string, f StoreOpener) {
	storesMu.Lock()
	defer storesMu.Unlock()
	if _, dup := stores[name]; dup {
		panic("cli: duplicate store " + name)
	}
	stores[name] = f
}

func storeNames() string {
	storesMu.RLock()
	defer storesMu.RUnlock()
	return strings.Join(sortedNames(stores), ", ")
}

// serverCmd is `runbox server start`.
type serverCmd struct {
	readFile func(string) ([]byte, error)
	listen   func(network, addr string) (net.Listener, error)
}

func (serverCmd) Name() string { return "start" }
func (serverCmd) Summary() string {
	return "serve the control plane API (/api/v1) and run submitted workflows"
}

type serverFlags struct {
	addr, store, tokens, cert, key, runner, workdir string
	config                                          string
	vars, secrets, secretsKey, hooks, logs, envs    string
	notifyURL, notifyKey, artifacts, oidc, cacheDir string
	workers                                         int
	native                                          bool
	runTimeout                                      time.Duration
}

func (c serverCmd) Run(ctx context.Context, args []string, io IO) int {
	if c.readFile == nil {
		c.readFile = os.ReadFile
	}
	if c.listen == nil {
		c.listen = net.Listen
	}
	fs := flags("runbox server start", "[flags]", io)
	var f serverFlags
	fs.StringVar(&f.addr, "listen", "127.0.0.1:8740", "address to serve on (plain HTTP: keep it on loopback, or set -tls-cert/-tls-key)")
	fs.StringVar(&f.store, "store", "memory", "state store, <name>[:<arg>]: "+storeNames())
	fs.StringVar(&f.tokens, "tokens", "", "tokens file: <name> <sha256> <scopes> lines (runbox server token makes one) (required)")
	fs.StringVar(&f.cert, "tls-cert", "", "TLS certificate file")
	fs.StringVar(&f.key, "tls-key", "", "TLS key file")
	fs.StringVar(&f.runner, "runner", "", "where in-process workers run jobs: "+runnerNames()+" (\"\": no workers)")
	fs.StringVar(&f.workdir, "workdir", "", "where run workspaces go (default: the system temp directory)")
	fs.StringVar(&f.config, "config", "", configUsage)
	fs.IntVar(&f.workers, "workers", 1, "in-process workers (with -runner)")
	fs.BoolVar(&f.native, "native", true, nativeUsage)
	fs.DurationVar(&f.runTimeout, "run-timeout", 0, "in-process workers stop a longer run (ends timed-out; default: only timeout-minutes)")
	fs.StringVar(&f.vars, "vars", "", "variables file (JSON, kept by the server; \"\": no variables)")
	fs.StringVar(&f.secrets, "secrets", "", "secrets file, sealed with -secrets-key (\"\": no secrets)")
	fs.StringVar(&f.secretsKey, "secrets-key", "", "the secrets file's key file (runbox server key makes one)")
	fs.StringVar(&f.logs, "logs", "", "keep run logs in files under this directory, not in the store (\"\": in the store)")
	fs.StringVar(&f.artifacts, "artifacts", "", "keep run artifacts in files under this directory (\"\": no artifacts)")
	fs.StringVar(&f.cacheDir, "cache-dir", "", cacheDirUsage)
	fs.StringVar(&f.oidc, "oidc", "", "also accept OpenID Connect ID tokens as this JSON file says (issuer, audience, rules; \"\": none)")
	fs.StringVar(&f.notifyURL, "notify-url", "", "POST each ended run to this URL as JSON (\"\": no notifications)")
	fs.StringVar(&f.notifyKey, "notify-key", "", "a key file: sign notifications with its contents (header "+notify.SignatureHeader+")")
	fs.StringVar(&f.hooks, "hooks", "", "webhooks file (JSON: {\"<name>\": {\"forge\": \"github\", \"secret\": …, \"workflows\": […]}}; \"\": none)")
	fs.StringVar(&f.envs, "environments", "", "deployment environments file (JSON: {\"<name>\": {\"branches\": […], \"reviewers\": […]}}; \"\": none protected)")
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || f.tokens == "" || f.runTimeout < 0 {
		fs.Usage()
		return ExitUsage
	}
	if err := c.serve(ctx, f, io); err != nil {
		fmt.Fprintf(io.Stderr, "runbox server: %v\n", err)
		return ExitFail
	}
	return ExitOK
}

func (c serverCmd) serve(ctx context.Context, f serverFlags, io IO) error {
	auth, tokens, err := c.auth(f)
	if err != nil {
		return err
	}
	st, closeStore, err := openStore(ctx, f.store)
	if err != nil {
		return err
	}
	defer closeStore()
	if f.logs != "" {
		st = store.WithLogs(st, &logfile.Files{Dir: f.logs})
	}
	vars, secrets, err := c.valueStores(f)
	if err != nil {
		return err
	}
	workers, err := serverWorkers(f)
	if err != nil {
		return err
	}
	hooks, envs, err := configFiles(ctx, f)
	if err != nil {
		return err
	}
	notifier, err := c.notifier(f)
	if err != nil {
		return err
	}
	ln, err := c.listen("tcp", f.addr)
	if err != nil {
		return err
	}
	fmt.Fprintf(io.Stderr, "runbox server: serving on %s (store %s, %d workers)\n", ln.Addr(), f.store, len(workers))
	report := func(err error) { fmt.Fprintf(io.Stderr, "runbox server: %v\n", err) }
	return server.Serve(ctx, ln, server.Config{Store: st, Queue: sched.New(wallClock{}, time.Minute), Auth: auth,
		Workers: workers, CertFile: f.cert, KeyFile: f.key, Report: report, Vars: vars, Secrets: secrets,
		Hooks: hooks, Notifier: notifier, Artifacts: artifactStore(f.artifacts), Tokens: tokens, Environments: envs})
}

// configFiles are the -hooks and -environments files, checked once here
// (both are read again on each use, so edits apply without a restart).
func configFiles(ctx context.Context, f serverFlags) (trigger.Hooks, env.Environments, error) {
	var hooks trigger.Hooks
	if f.hooks != "" {
		hooks = trigger.HookFile{Path: f.hooks}
		if _, err := hooks.Hooks(ctx); err != nil {
			return nil, nil, fmt.Errorf("-hooks: %w", err)
		}
	}
	var envs env.Environments
	if f.envs != "" {
		file := env.File{Path: f.envs}
		if _, err := file.Load(); err != nil {
			return nil, nil, fmt.Errorf("-environments: %w", err)
		}
		envs = file
	}
	return hooks, envs, nil
}

// auth is the -tokens file, then the -oidc issuer's ID tokens if given.
// The tokens file is read on each request (server.TokenFile), so tokens
// issued or revoked over the admin API (or by editing it) apply at once.
func (c serverCmd) auth(f serverFlags) (api.Auth, api.TokenStore, error) {
	raw, err := c.readFile(f.tokens)
	if err != nil {
		return nil, nil, err
	}
	if _, err := server.ReadTokens(strings.NewReader(string(raw))); err != nil {
		return nil, nil, fmt.Errorf("-tokens: %w", err)
	}
	toks := &server.TokenFile{Path: f.tokens}
	if f.oidc == "" {
		return toks, toks, nil
	}
	raw, err = c.readFile(f.oidc)
	if err != nil {
		return nil, nil, err
	}
	cfg, err := oidc.ReadConfig(raw, func(s api.Scope) bool { return server.Scopes[s] })
	if err != nil {
		return nil, nil, fmt.Errorf("-oidc: %w", err)
	}
	return api.Chain{toks, oidc.New(cfg, nil)}, toks, nil
}

// artifactStore is the -artifacts directory (nil: none).
func artifactStore(dir string) rstore.Artifacts {
	if dir == "" {
		return nil
	}
	return rstore.ArtifactDir{Dir: dir}
}

// notifier is the -notify-url webhook, signed with -notify-key's contents.
func (c serverCmd) notifier(f serverFlags) (notify.Notifier, error) {
	if f.notifyURL == "" {
		if f.notifyKey != "" {
			return nil, errors.New("-notify-key needs -notify-url")
		}
		return nil, nil
	}
	if u, err := url.Parse(f.notifyURL); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("-notify-url %q: want an http(s) URL", f.notifyURL)
	}
	w := notify.Webhook{URL: f.notifyURL}
	if f.notifyKey != "" {
		key, err := c.readFile(f.notifyKey)
		if err != nil {
			return nil, fmt.Errorf("-notify-key: %w", err)
		}
		w.Key = []byte(strings.TrimSpace(string(key)))
	}
	return w, nil
}

// valueStores are the -vars and -secrets files (QUESTIONS.md Q29), each
// scope in a file beside them (<file>.workflow.<name>, Q35).
func (c serverCmd) valueStores(f serverFlags) (vars, secrets kv.Store, err error) {
	if f.vars != "" {
		vars = kv.FileScopes(f.vars, nil)
	}
	if (f.secrets == "") != (f.secretsKey == "") {
		return nil, nil, errors.New("-secrets and -secrets-key go together")
	}
	if f.secrets == "" {
		return vars, nil, nil
	}
	raw, err := c.readFile(f.secretsKey)
	if err != nil {
		return nil, nil, err
	}
	key, err := kv.ParseKey(string(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("-secrets-key: %w", err)
	}
	return vars, kv.FileScopes(f.secrets, key), nil
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

func openStore(ctx context.Context, spec string) (store.Store, func() error, error) {
	name, arg, _ := strings.Cut(spec, ":")
	storesMu.RLock()
	open, ok := stores[name]
	storesMu.RUnlock()
	if !ok {
		return nil, nil, fmt.Errorf("-store %q: want one of %s", name, storeNames())
	}
	st, closeFn, err := open(ctx, arg)
	if err != nil {
		return nil, nil, fmt.Errorf("-store %s: %w", name, err)
	}
	return st, closeFn, nil
}

// serverWorkers are the in-process workers; each run gets the -runner's
// runner with the run's workspace and an event sink into the store.
func serverWorkers(f serverFlags) ([]*worker.Worker, error) {
	if f.runner == "" {
		return nil, nil
	}
	ws, err := newWorkers(workerSpec{runner: f.runner, workdir: f.workdir, prefix: "local-", n: f.workers, noNative: !f.native,
		caches: cacheStore(f.cacheDir), config: f.config})
	for _, w := range ws {
		w.RunTimeout = f.runTimeout
	}
	return ws, err
}

// workerSpec is what newWorkers makes: n workers named prefix1, prefix2,
// … running jobs with runner, the runs' workspaces under workdir.
type workerSpec struct {
	runner, workdir, prefix string
	config                  string // the runner's -config
	hostEnv                 map[string]string
	n                       int
	noNative                bool
	caches                  rstore.Caches // this host's job caches (nil: none)
}

// newWorkers makes s's workers, whose runs get the named runner with the
// run's workspace, an event sink and the run's artifacts.
func newWorkers(s workerSpec) ([]*worker.Worker, error) {
	runnersMu.RLock()
	factory, ok := runners[s.runner]
	runnersMu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("-runner %q: want one of %s", s.runner, runnerNames())
	}
	if s.hostEnv == nil {
		s.hostEnv = envMap(os.Environ())
	}
	runner := func(j worker.Job) (exec.Runner, error) {
		return factory(RunContext{File: j.Run.Workflow, Source: j.Run.Source, Workdir: j.Workdir, Env: map[string]string{}, HostEnv: s.hostEnv, Events: j.Events,
			Secrets: j.Secrets, NoNative: s.noNative, Caches: s.caches, Artifacts: j.Artifacts, RunID: j.Run.ID, Config: s.config,
			Untrusted: j.Run.Untrusted})
	}
	var out []*worker.Worker
	for i := range s.n {
		out = append(out, &worker.Worker{Name: fmt.Sprint(s.prefix, i+1), Labels: workerLabels(s.runner), Runner: runner, Dir: s.workdir,
			Heartbeat: 10 * time.Second})
	}
	return out, nil
}

// keyCmd is `runbox server key`.
type keyCmd struct{}

func (keyCmd) Name() string { return "key" }
func (keyCmd) Summary() string {
	return "make a key for -secrets-key: prints it (put it in a file only the server reads, mode 0600)"
}

func (keyCmd) Run(_ context.Context, args []string, io IO) int {
	fs := flags("runbox server key", "", io)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return ExitUsage
	}
	fmt.Fprintln(io.Stdout, kv.NewKey())
	return ExitOK
}

// tokenCmd is `runbox server token <name> <scope>...`.
type tokenCmd struct{}

func (tokenCmd) Name() string { return "token" }
func (tokenCmd) Summary() string {
	return "make an API token: prints the token, then its tokens-file line (keep the token secret)"
}

func (tokenCmd) Run(_ context.Context, args []string, io IO) int {
	fs := flags("runbox server token", "<name> <scope>... (scopes: runs:read, runs:write, workers:run, pools:run, vars:read, vars:write, secrets:write)", io)
	if code, ok := parse(fs, args); !ok {
		return code
	}
	if fs.NArg() < 2 {
		fs.Usage()
		return ExitUsage
	}
	var scopes []api.Scope
	for _, s := range fs.Args()[1:] {
		scopes = append(scopes, api.Scope(s))
	}
	tok, line, err := server.NewToken(fs.Arg(0), scopes)
	if err != nil {
		fmt.Fprintf(io.Stderr, "runbox server token: %v\n", err)
		return ExitFail
	}
	fmt.Fprintf(io.Stdout, "%s\n%s\n", tok, line)
	return ExitOK
}
