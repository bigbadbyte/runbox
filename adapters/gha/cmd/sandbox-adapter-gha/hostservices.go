package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
	hostsvcs "github.com/bigbadbyte/runbox/adapters/ci/services"
)

// svcMode is a host service subcommand (gha-scaleset's and runbox 1.0's):
//
//	sandbox-adapter-gha dns [flags]                        the runner DNS forwarder (unit runbox-dns)
//	sandbox-adapter-gha dns-config -key k                  one resolved dns value, for scripts
//	sandbox-adapter-gha registry-cache [flags]             the registry cache (unit runbox-registry-cache)
//	sandbox-adapter-gha registry-cache-storage [-owner u]  root step: cache dir / disk image
//	sandbox-adapter-gha registry-cache-config -key k       one resolved registryCache value
//
// They read the same config (file, env, flags) without secrets: no GitHub
// credentials are needed or read.
type svcMode struct {
	name  string // "" = not a service subcommand
	key   string // -key of the *-config modes
	owner string // -owner of registry-cache-storage
}

// defaultCacheOwner owns the registry cache's files (runbox 1.0's user).
const defaultCacheOwner = "runbox-registry-cache"

// leadFlags may come before a subcommand: "-instance x dns" works.
var leadFlags = map[string]bool{"instance": true, "config": true}

// svcIndex is the subcommand's position: the first argument after any
// leading -instance/-config flags (-1 if there is none).
func svcIndex(args []string) int {
	for i := 0; i < len(args); i++ {
		k, _, eq := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		switch {
		case !strings.HasPrefix(args[i], "-"):
			return i
		case !leadFlags[k]:
			return -1
		case !eq:
			i++
		}
	}
	return -1
}

// parseSvcMode strips a service subcommand (first, or after -instance /
// -config) and its own flags.
func parseSvcMode(args []string) (svcMode, []string) {
	m := svcMode{owner: defaultCacheOwner}
	i := svcIndex(args)
	if i < 0 {
		return m, args
	}
	lead, rest := args[:i:i], args[i+1:]
	switch args[i] {
	case "dns", "registry-cache", "gateway":
		m.name = args[i]
	case "dns-config", "registry-cache-config", "gateway-config":
		m.name = args[i]
		m.key, rest = takeValue(rest, "-key", "")
	case "registry-cache-storage":
		m.name = args[i]
		m.owner, rest = takeValue(rest, "-owner", m.owner)
	default:
		return m, args
	}
	args = append(lead, rest...)
	switch m.name {
	case "gateway":
		m.name = "registry-cache"
	case "gateway-config":
		m.name = "registry-cache-config"
	}
	return m, args
}

// takeValue removes "<name> <value>" from args; def if absent.
func takeValue(args []string, name, def string) (string, []string) {
	var rest []string
	for i := 0; i < len(args); i++ {
		if args[i] == name && i+1 < len(args) {
			def = args[i+1]
			i++
			continue
		}
		rest = append(rest, args[i])
	}
	return def, rest
}

// svcHandlers serve each mode; tests replace them.
var svcHandlers = map[string]func(context.Context, *config.Resolved, svcMode, io.Writer, *slog.Logger) error{
	"dns": func(ctx context.Context, res *config.Resolved, _ svcMode, _ io.Writer, log *slog.Logger) error {
		return hostsvcs.ServeDNS(ctx, res, log)
	},
	"dns-config": func(_ context.Context, res *config.Resolved, m svcMode, out io.Writer, _ *slog.Logger) error {
		return printValue(out, m.key, hostsvcs.DNSValue, res)
	},
	"registry-cache": func(ctx context.Context, res *config.Resolved, _ svcMode, _ io.Writer, log *slog.Logger) error {
		return hostsvcs.ServeRegistryCache(ctx, res, log)
	},
	"registry-cache-config": func(_ context.Context, res *config.Resolved, m svcMode, out io.Writer, _ *slog.Logger) error {
		return printValue(out, m.key, hostsvcs.CacheValue, res)
	},
	"registry-cache-storage": func(_ context.Context, res *config.Resolved, m svcMode, _ io.Writer, log *slog.Logger) error {
		return hostsvcs.PrepareCacheStorage(res, log, m.owner)
	},
}

func printValue(out io.Writer, key string, get func(*config.Resolved, string) (string, error), res *config.Resolved) error {
	if key == "" {
		return errors.New("-key is required")
	}
	v, err := get(res, key)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, v)
	return err
}

// runService loads the config without secrets and runs m (done = it was a
// service subcommand).
func runService(ctx context.Context, m svcMode, args []string, stderr io.Writer, d deps) (bool, error) {
	if m.name == "" {
		return false, nil
	}
	fs, f := newFlagSet(stderr)
	res, err := loadServiceConfig(fs, f, args, d.env)
	if err != nil {
		return true, fmt.Errorf("config: %w", err)
	}
	if res == nil {
		oneShot(f, res, d.stdout)
		return true, nil
	}
	startLogger(d.stdout, res, &d)
	if err := svcHandlers[m.name](ctx, res, m, d.stdout, d.log); err != nil {
		return true, fmt.Errorf("%s: %w", m.name, err)
	}
	return true, nil
}
