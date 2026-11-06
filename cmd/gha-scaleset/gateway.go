package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/config"
	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/gateway"
)

// runGateway is `gha-scaleset gateway`: the registry gateway service (rfc
// GHA-006). It reads the same config as the daemon, needs no Docker access and
// no privileges: only its cache dir, its listen address and the control socket.
func runGateway(res *config.Resolved, log *slog.Logger) error {
	gc := res.Gateway
	if !gc.Enabled {
		return errors.New("gateway.enabled is false")
	}
	// registries served = union of every profile's runner.registries
	seen := map[string]bool{}
	var regs []string
	for _, p := range res.Profiles {
		for _, r := range p.Run.Registries {
			if n := gateway.NormRegistry(r); !seen[n] {
				seen[n] = true
				regs = append(regs, n)
			}
		}
	}
	sort.Strings(regs)
	if len(regs) == 0 {
		log.Warn("no profile routes any registry through the gateway (runner.registries); serving nothing")
	}
	anon := map[string]gateway.Creds{}
	for r, c := range gc.Anonymous {
		u, err1 := os.ReadFile(c.UsernameFile)
		p, err2 := os.ReadFile(c.PasswordFile)
		if err := errors.Join(err1, err2); err != nil {
			return fmt.Errorf("gateway.anonymous.%s: %w", r, err)
		}
		anon[gateway.NormRegistry(r)] = gateway.Creds{Username: strings.TrimSpace(string(u)), Secret: strings.TrimSpace(string(p))}
		log.Warn("gateway uses shared credentials for anonymous pulls", "registry", r)
	}

	if err := os.MkdirAll(gc.Dir, 0o750); err != nil {
		return err
	}
	configured, _ := config.ParseSize(gc.Storage.Limit)
	total, free := fsSize(gc.Dir)
	dec := gateway.DecideLimit(configured, total, free)
	log.Info("gateway cache "+dec.String(), "dir", gc.Dir, "cap", gc.Storage.Cap)

	store, err := gateway.OpenStore(gc.Dir, nil)
	if err != nil {
		return fmt.Errorf("open cache: %w", err)
	}
	pol := gateway.Policy{Limit: dec.Limit, HardCap: gc.Storage.Cap == "hard",
		HighWater: gc.Eviction.HighWater, LowWater: gc.Eviction.LowWater,
		Strategy: gateway.Strategy(gc.Eviction.Strategy), MaxAge: gc.Eviction.MaxAge.Duration}
	for _, x := range gc.Eviction.Exclude {
		pol.Exclude = append(pol.Exclude, regexp.MustCompile(x)) // validated at load
	}
	if err := pol.Validate(); err != nil {
		return err
	}
	ev := gateway.NewEvictor(store, pol, nil)
	runners := gateway.NewRunners()
	gw := gateway.New(gateway.Options{Registries: regs, Anonymous: anon, Room: ev.Room,
		UpstreamTimeout: gc.UpstreamTimeout.Duration, Logger: log.With("component", "gateway")}, runners, store)
	log.Info("gateway serving", "listen", gc.Listen, "registries", strings.Join(regs, ","),
		"cached", store.Count(), "used", gateway.HumanBytes(store.Used()))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	pub, err := net.Listen("tcp", gc.Listen)
	if err != nil {
		return fmt.Errorf("gateway.listen: %w", err)
	}
	ctl, err := gateway.ListenUnix(gc.Control, 0o660)
	if err != nil {
		pub.Close()
		return fmt.Errorf("gateway.control: %w", err)
	}
	// Generous write timeout: a large layer through a slow upstream takes minutes.
	pubSrv := &http.Server{Handler: gateway.Public(gw, runners), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute}
	ctlSrv := &http.Server{Handler: gateway.Control(runners, gw, store, func() int64 { return dec.Limit }), ReadHeaderTimeout: 5 * time.Second}
	errc := make(chan error, 2)
	go func() { errc <- pubSrv.Serve(pub) }()
	go func() { errc <- ctlSrv.Serve(ctl) }()

	go func() {
		t := time.NewTicker(gc.Eviction.SweepInterval.Duration)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if r := ev.Sweep(); r.Removed > 0 {
					log.Info("cache sweep", "reason", r.Reason, "removed", r.Removed, "freed", gateway.HumanBytes(r.Freed),
						"used", gateway.HumanBytes(r.After), "limit", gateway.HumanBytes(dec.Limit))
				}
			}
		}
	}()

	select {
	case <-ctx.Done():
	case err := <-errc:
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("gateway server", "err", err)
		}
	}
	sctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	_ = pubSrv.Shutdown(sctx)
	_ = ctlSrv.Shutdown(sctx)
	_ = os.Remove(gc.Control)
	log.Info("gateway stopped")
	return nil
}

// fsSize returns total and free bytes of the filesystem holding dir.
func fsSize(dir string) (total, free int64) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, 0
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize)
}

// gatewayValue returns one resolved gateway setting for shell helpers.
func gatewayValue(res *config.Resolved, key string) (string, error) {
	g := res.Gateway
	switch key {
	case "gateway.enabled":
		return fmt.Sprint(g.Enabled), nil
	case "gateway.dir":
		return g.Dir, nil
	case "gateway.listen":
		return g.Listen, nil
	case "gateway.control":
		return g.Control, nil
	case "gateway.storage.image":
		return g.Storage.Image, nil
	case "gateway.storage.preallocate":
		return fmt.Sprint(g.Storage.Preallocate), nil
	case "gateway.storage.limitBytes":
		n, err := config.ParseSize(g.Storage.Limit)
		return fmt.Sprint(n), err
	case "gateway.port":
		_, port, err := net.SplitHostPort(g.Listen)
		return port, err
	}
	return "", fmt.Errorf("unknown gateway key %q", key)
}
