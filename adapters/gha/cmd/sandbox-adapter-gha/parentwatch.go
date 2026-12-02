package main

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/configuration"
	"github.com/bigbadbyte/runbox/adapters/gha/privdrop"
)

// parentWatch (gha-scaleset rfc GHA-029 §5): with user:, the root parent
// owns the document source. It keeps the child's copy (docFile, 0640
// root:<gid>) current; after a change it SIGHUPs the child (which reloads
// in-process) or, when a restart-class key changed, SIGTERMs it and asks
// for a restart.
type parentWatch struct {
	docFile string
	gid     int
	doc     *configuration.Reloadable
	resolve resolveDoc
	log     *slog.Logger
	chown   func(*os.File, int, int) error

	mu      sync.Mutex
	current *config.Resolved
	signal  func(os.Signal) error // set once the child runs
	restart bool                  // a restart-class change stopped the child
}

// docFileFor: the child's copy of the document, in this daemon's state dir
// (two daemons on one host don't share it), else /run.
func docFileFor(state string) string {
	if state != "" {
		return filepath.Join(state, "config-document.yaml")
	}
	return filepath.Join("/run/sandbox-adapter-gha", "config-document.yaml")
}

// watchSpec: what the parent watcher needs.
type watchSpec struct {
	src     config.ConfigSource
	cfgPath string
	docFile string
	gid     int // the child's group (reads docFile)
	resolve resolveDoc
	chown   func(*os.File, int, int) error // nil = (*os.File).Chown
}

func newParentWatch(ws watchSpec, first *config.Resolved, log *slog.Logger) (*parentWatch, error) {
	src, _, err := ownedDocSource(ws.src, ws.cfgPath, log)
	if err != nil {
		return nil, err
	}
	w := &parentWatch{docFile: ws.docFile, gid: ws.gid, resolve: ws.resolve, log: log, current: first, chown: ws.chown}
	if w.chown == nil {
		w.chown = func(f *os.File, uid, gid int) error { return f.Chown(uid, gid) }
	}
	w.doc = configuration.NewReloadable(configuration.WithWholeSource(src), configuration.WithLogger(log))
	if err := w.doc.Load(context.Background()); err != nil {
		log.Warn("config: initial read for the reload watcher failed; retried", "err", err)
	}
	if err := w.writeDoc(); err != nil {
		return nil, err
	}
	w.doc.OnChange([]string{configuration.AnyKey}, func(configuration.Change) { w.changed() })
	return w, nil
}

// writeDoc: the current document, atomically, readable by the child.
func (w *parentWatch) writeDoc() error {
	b, err := yamlOf(w.doc)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(w.docFile), 0o750); err != nil {
		return err
	}
	// The state dir is the dropped user's: never follow or reuse a path
	// it may have planted; chown the file we created, by handle.
	tmp := w.docFile + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o640)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		_ = w.chown(f, 0, w.gid)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp, w.docFile)
}

// changed: the document changed: resolve; restart-class keys stop the
// child (and ask for a restart), anything else is written for the child
// and signalled.
func (w *parentWatch) changed() {
	b, err := yamlOf(w.doc)
	var res *config.Resolved
	if err == nil {
		res, err = w.resolve(b)
	}
	if err != nil {
		w.log.Error("config reload: the new config does not resolve; keeping the current one", "err", err)
		return
	}
	w.mu.Lock()
	old := w.current
	w.current = res
	sig := w.signal
	w.mu.Unlock()
	if err := w.writeDoc(); err != nil {
		w.log.Error("config reload: write the document for the daemon", "err", err)
		return
	}
	keys := restartKeys(old, res)
	switch {
	case sig == nil:
	case len(keys) > 0:
		w.log.Warn("config reload: these keys need a restart (root phase or another service); restarting gracefully, busy runners keep running",
			"keys", strings.Join(keys, ","))
		w.mu.Lock()
		w.restart = true
		w.mu.Unlock()
		_ = sig(syscall.SIGTERM)
	default:
		_ = sig(syscall.SIGHUP)
	}
}

// restartKeys: why a reload from a to b needs a restart: changed
// restart-class keys of profiles present on both sides, plus any change of
// what the root phase was built from (rootShape). Added or removed
// profiles alone are the supervisor's.
func restartKeys(a, b *config.Resolved) []string {
	diff := configuration.Diff(configuration.NewStatic(a.Tree()), configuration.NewStatic(b.Tree()), config.IsSecretKey)
	keys := make([]string, 0, len(diff))
	for _, d := range diff {
		keys = append(keys, diffKey(d))
	}
	out := restartOnly(keys, profileIDs(a), profileIDs(b))
	for _, k := range rootShapeChanged(a, b) {
		out = append(out, "root:"+k)
	}
	return out
}

// restartOnly filters changed keys to restart-class keys of profiles that
// exist before and after (or root keys).
func restartOnly(keys []string, before, after map[string]bool) []string {
	var out []string
	for _, k := range keys {
		if rest, ok := strings.CutPrefix(k, "profiles."); ok {
			id, _, _ := strings.Cut(rest, ".")
			if !before[id] || !after[id] {
				continue // added or removed profile: topology
			}
		}
		if reloadClassOf(k) == config.ReloadRestart {
			out = append(out, k)
		}
	}
	return out
}

func profileIDs(r *config.Resolved) map[string]bool {
	out := map[string]bool{}
	for _, p := range r.Profiles {
		out[p.ID] = true
	}
	return out
}

// onStart reloads on the interval and on SIGHUP while the child lives; it
// is the hook privdrop.ExecWith calls. The SIGHUP handler is registered
// here, before the child starts (ExecWith doesn't forward SIGHUP with an
// onStart hook), so a reload sent at any time never ends the parent.
func (w *parentWatch) onStart(ctx context.Context, cs config.ConfigSource) func(func(os.Signal) error) {
	ld := configuration.NewReloader(w.doc, cs.Interval.Duration, timeoutOr(cs))
	onSIGHUP(ctx, ld.Trigger)
	return func(sig func(os.Signal) error) {
		w.mu.Lock()
		w.signal = sig
		w.mu.Unlock()
		ld.Run(ctx)
	}
}

// restarting: a restart-class change ended the child.
func (w *parentWatch) restarting() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.restart
}

// parentWatcher: the root parent's config watcher (nil when it can't
// start, which only disables reloads).
func parentWatcher(ctx context.Context, res *config.Resolved, rs reloadSpec, d deps) (*parentWatch, func(func(os.Signal) error)) {
	_, gid, _, err := privdrop.Target(res.User)
	if err != nil {
		return nil, nil
	}
	log := d.log.With("component", "config")
	ws := watchSpec{src: res.ConfigSource, cfgPath: rs.cfgPath, docFile: docFileFor(stateDir(d.env, d.mkdir)), gid: int(gid),
		resolve: withGateway(docResolver(rs.args, d.env), res), chown: d.fchown}
	w, err := newParentWatch(ws, res, log)
	if err != nil {
		log.Error("config reload disabled", "err", err)
		return nil, nil
	}
	return w, w.onStart(ctx, res.ConfigSource)
}

// scrubSourceSecret: the watcher holds the source's secret; the child must
// never see it.
func scrubSourceSecret() { _ = os.Unsetenv(config.EnvName("config.src.secret")) }
