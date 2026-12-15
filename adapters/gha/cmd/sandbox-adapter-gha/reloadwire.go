package main

import (
	"context"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	"github.com/bigbadbyte/runbox/adapters/ci/configuration"
)

// Reload wiring (gha-scaleset rfc GHA-029 §5, §6).
//
// Without user: one process: the document source (the -config file, or
// config.src), the reloader, and the supervisor.
//
// With user: the root parent owns the source and its secret (parentwatch.go).
// On every change it resolves the document, then either writes it to
// docFile and sends SIGHUP to the child, which reloads from docFile
// in-process, or, for a restart-class change, stops the child gracefully
// and exits with restartCode (systemd starts the unit again). The child
// never sees the source or its secret.

// restartCode: exit code asking systemd (Restart=always) for a new start.
const restartCode = 75

// envDocFile: in the child, the document the parent keeps current.
var envDocFile = "GHA_SCALESET_CONFIG_DOC"

// docSourceFor: the document source of this process: in a dropped child
// the copy the root parent keeps current; else the owned source.
func docSourceFor(cs config.ConfigSource, cfgPath string, d deps, log *slog.Logger) (configuration.Source, error) {
	if f, ok := d.env.lookup(envDocFile); ok && f != "" && d.child() {
		return configuration.FileSource{Path: f}, nil
	}
	src, _, err := ownedDocSource(cs, cfgPath, log)
	return src, err
}

// docResolver resolves a document exactly as loadConfig resolves -config:
// defaults < document < env < flags, aux and volume overrides from env
// and the original arguments.
func docResolver(args []string, env envSource) resolveDoc {
	return func(doc []byte) (*config.Resolved, error) {
		fs, f := newFlagSet(io.Discard)
		return loadDocConfig(fs, f, args, env, doc)
	}
}

// reloadSpec is what startReload needs besides the running config.
type reloadSpec struct {
	cfgPath string
	args    []string
	obs     reloadObserver // nil = none
}

// startReload sets up the document reloader of a running daemon (child or
// single process) and its triggers: config.interval and SIGHUP.
func startReload(ctx context.Context, res *config.Resolved, rs reloadSpec, d deps) *reloader {
	log := d.log.With("component", "config")
	src, err := docSourceFor(res.ConfigSource, rs.cfgPath, d, log)
	if err != nil {
		log.Error("config source; reloading the -config file instead", "err", err)
		src = fileSource(rs.cfgPath)
	}
	doc := configuration.NewReloadable(configuration.WithWholeSource(src), configuration.WithLogger(log))
	if err := doc.Load(ctx); err != nil {
		log.Warn("config reload: initial read failed; reloads retry", "err", err)
	}
	rl := newReloader(doc, withGateway(docResolver(rs.args, d.env), res), res, log)
	if rs.obs != nil {
		rl.obs = rs.obs
	}
	ld := configuration.NewReloader(loadFunc(rl.load), res.ConfigSource.Interval.Duration, timeoutOr(res.ConfigSource))
	onSIGHUP(ctx, ld.Trigger) // registered before startReload returns
	go ld.Run(ctx)
	return rl
}

// restartOnRootKeys: a change of a restart-class key can't be applied by
// this (possibly dropped) process: restart asks for a graceful restart.
func restartOnRootKeys(rl *reloader, restart func(), log *slog.Logger) {
	started := rl.current() // what this process's root phase was built from
	rl.effective.OnChange([]string{configuration.AnyKey}, func(c configuration.Change) {
		keys := restartOnly(c.Keys, treeProfiles(c.Old), treeProfiles(c.New))
		for _, k := range rootShapeChanged(started, rl.current()) {
			keys = append(keys, "root:"+k)
		}
		if len(keys) > 0 {
			log.Warn("config reload: these keys need a restart (root phase or another service); restarting gracefully, busy runners keep running",
				"keys", strings.Join(keys, ","))
			restart()
		}
	})
}

// withGateway: a reloaded config gets its "auto" listen addresses resolved
// with the running config's gateway (gha-scaleset rfc GHA-020), and its
// runner.runtime auto with the running config's boot probe, so an
// unchanged setting doesn't read as a change.
func withGateway(resolve resolveDoc, running *config.Resolved) resolveDoc {
	return func(doc []byte) (*config.Resolved, error) {
		r, err := resolve(doc)
		if err != nil {
			return nil, err
		}
		if gw, ok := runningGateway(running); ok {
			r.ResolveListen(gw)
		}
		if running.Probe != nil { // runner.runtime auto as at boot; no new probes (RFC 011)
			if err := r.ApplyRuntimes(running.Probe.Prober()); err != nil {
				return nil, err
			}
		}
		return r, nil
	}
}

// runningGateway: the gateway the running config's auto listens resolved to.
func runningGateway(r *config.Resolved) (netip.Addr, bool) {
	for _, l := range []string{r.RegistryCache.Listen, r.DNS.Listen} {
		if h := config.ListenHost(l); h != "" {
			if a, err := netip.ParseAddr(h); err == nil {
				return a, true
			}
		}
	}
	return netip.Addr{}, false
}

// treeProfiles: the profile ids in an effective tree.
func treeProfiles(c configuration.Reader) map[string]bool {
	out := map[string]bool{}
	for _, k := range c.Keys("profiles.*") {
		id, _, _ := strings.Cut(strings.TrimPrefix(k, "profiles."), ".")
		out[id] = true
	}
	return out
}

// loadFunc adapts a load function to configuration.Configuration for the
// Reloader (only Load is used).
type loadFunc func(ctx context.Context) error

func (f loadFunc) Load(ctx context.Context) error { return f(ctx) }

func (loadFunc) Get(string) string                                    { return "" }
func (loadFunc) Value(string) (any, bool)                             { return nil, false }
func (loadFunc) Has(string) bool                                      { return false }
func (loadFunc) Keys(string) []string                                 { return nil }
func (loadFunc) Set(string, any) (any, error)                         { return nil, configuration.ErrReadOnly }
func (loadFunc) Remove(string) (any, error)                           { return nil, configuration.ErrReadOnly }
func (loadFunc) Sub(string) configuration.Configuration               { return nil }
func (loadFunc) Snapshot() configuration.Configuration                { return nil }
func (loadFunc) OnChange([]string, func(configuration.Change)) func() { return func() {} }

// onSIGHUP calls trigger on every SIGHUP (systemctl reload) until ctx
// ends. The handler is registered before it returns, so a SIGHUP right
// after never hits Go's default action (exit).
func onSIGHUP(ctx context.Context, trigger func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGHUP)
	go func() {
		defer signal.Stop(ch)
		for {
			select {
			case <-ctx.Done():
				return
			case <-ch:
				trigger()
			}
		}
	}()
}

// changedImageSize: a reload changed some cloned volume's image size.
func changedImageSize(keys []string) bool {
	for _, k := range keys {
		if strings.Contains(k, ".volumes.") && strings.HasSuffix(k, ".source.clone.image.size") {
			return true
		}
	}
	return false
}
