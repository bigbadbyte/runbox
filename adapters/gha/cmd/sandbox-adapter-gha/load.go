package main

import (
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"

	"github.com/bigbadbyte/runbox/adapters/ci/config"
)

// cliFlags are the command's own flags (gha-scaleset's names); every config
// key is a flag as well (config.Flags).
type cliFlags struct {
	printCfg, showVersion, printSchema *bool
	path, volumeRollback, only         *string
	instance                           *string
	check, setupNet, stickyReset       *bool
	checkRuntimes                      *bool
	killBusy, deleteSet                *bool
	apply                              func(*config.Config) error
}

func newFlagSet(stderr io.Writer) (*flag.FlagSet, *cliFlags) {
	fs := flag.NewFlagSet("sandbox-adapter-gha", flag.ContinueOnError)
	fs.SetOutput(stderr)
	f := &cliFlags{
		path:  fs.String("config", "", "YAML config file (optional; every key can also be given as a flag below)"),
		check: fs.Bool("check", false, "check the config, sandbox backend and GitHub credentials, then exit"),
		setupNet: fs.Bool("setup-network", false, "as root: create or adopt runner.network, install its firewall and write the runner slices "+
			"(limits.*, mins), then exit (with -check: verify the network only)"),
		volumeRollback: fs.String("volume-rollback", "", "as root: make the previous base of the named cloned volume (volumes.<name> with source.clone) "+
			"active again and exit (every volume sharing its uri sees it; running runners keep their clones; rfc GHA-032)"),
		checkRuntimes: fs.Bool("check-runtimes", false, "probe every runtime of runner.runtimePrecedence and every runtime a profile names, "+
			"print which this host can run and what each profile's runner.runtime resolves to, then exit (non-zero if a profile can't run)"),
		deleteSet: fs.Bool("delete-scaleset", false, "delete the selected profiles' scale sets from GitHub and exit (needs -profile)"),
		killBusy:  fs.Bool("kill-busy-on-exit", false, "on shutdown also remove runners that are running a job"),
		stickyReset: fs.Bool("sticky-reset", false, "drop the selected profiles' kept runner state (runner.sticky) and exit (needs -profile; "+
			"a runner that is up keeps its state until removed)"),
		only:        fs.String("profile", "", "comma-separated profiles to act on (default: all active). Profiles: \"default\" (root) and aux.<name>"),
		printCfg:    fs.Bool("print-config", false, "print the effective config and exit"),
		printSchema: fs.Bool("print-schema", false, "print the config JSON Schema and exit"),
		showVersion: fs.Bool("version", false, "print version and exit"),
		instance: fs.String(instanceFlag, "", "install name: a second install on this host (dev, test) with its own containers, slices, "+
			"firewall chains, network, user ids and directories; default gha-scaleset's names (env "+instanceEnv+"; RFC 002)"),
	}
	f.apply = config.Flags(fs)
	return fs, f
}

// loadConfig is gha-scaleset's load order: defaults < file < env < flags,
// then aux profiles resolved, unported features refused and -profile
// applied.
func loadConfig(fs *flag.FlagSet, f *cliFlags, args []string, env envSource) (*config.Resolved, error) {
	return loadWith(fs, f, args, env, nil)
}

// loadServiceConfig is loadConfig for the host service subcommands: no
// secret file is read and no CI credentials are required.
func loadServiceConfig(fs *flag.FlagSet, f *cliFlags, args []string, env envSource) (*config.Resolved, error) {
	return loadResolved(fs, f, loadArgs{args: args, env: env, resolve: config.ResolveLocal})
}

// loadDocConfig is loadConfig with doc as the -config file's content (a
// config reload, gha-scaleset rfc GHA-029).
func loadDocConfig(fs *flag.FlagSet, f *cliFlags, args []string, env envSource, doc []byte) (*config.Resolved, error) {
	if doc == nil {
		doc = []byte{}
	}
	return loadWith(fs, f, args, env, doc)
}

// loadWith: doc nil = read -config; else doc is its content.
func loadWith(fs *flag.FlagSet, f *cliFlags, args []string, env envSource, doc []byte) (*config.Resolved, error) {
	return loadResolved(fs, f, loadArgs{args: args, env: env, doc: doc, resolve: config.Resolve})
}

// loadArgs are loadResolved's inputs; resolve is config.Resolve or a variant.
type loadArgs struct {
	args    []string
	env     envSource
	doc     []byte
	resolve func(root *config.Config, env, flags []config.AuxOverride) (*config.Resolved, error)
}

func loadResolved(fs *flag.FlagSet, f *cliFlags, la loadArgs) (*config.Resolved, error) {
	args, env, doc := la.args, la.env, la.doc
	args = config.RenameDeprecatedArgs(args)
	if err := config.CheckRemovedArgs(args); err != nil {
		return nil, err
	}
	args, auxFlags, err := config.ExtractAuxArgs(args)
	if err != nil {
		return nil, err
	}
	args, volFlags, err := config.RootVolumeArgs(args)
	if err != nil {
		return nil, err
	}
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	if *f.showVersion || *f.printSchema {
		return nil, nil
	}
	cfg, err := loadRoot(f, volFlags, env, doc)
	if err != nil {
		return nil, err
	}
	auxEnv, err := config.AuxEnv(env.environ())
	if err != nil {
		return nil, err
	}
	res, err := la.resolve(cfg, auxEnv, auxFlags)
	if err != nil {
		return nil, err
	}
	if err := config.CheckPorted(res); err != nil {
		return nil, err
	}
	return res, selectProfiles(res, *f.only)
}

func loadRoot(f *cliFlags, volFlags []config.AuxOverride, env envSource, doc []byte) (*config.Config, error) {
	cfg := config.Default()
	var err error
	switch {
	case doc != nil:
		err = config.LoadBytes(cfg, doc, cmpOr(*f.path, "config"))
	case *f.path != "":
		err = config.LoadFile(cfg, *f.path)
	}
	if err != nil {
		return nil, err
	}
	if err := config.ApplyEnv(cfg, env.lookup); err != nil {
		return nil, err
	}
	if err := f.apply(cfg); err != nil {
		return nil, err
	}
	volEnv, err := config.RootVolumeEnv(env.environ())
	if err != nil {
		return nil, err
	}
	return cfg, config.ApplyRootVolumes(cfg, volEnv, volFlags)
}

// envSource is the process environment.
type envSource struct {
	lookup  func(string) (string, bool)
	environ func() []string
}

// sourceArgs: the config source settings from env and the command line
// only (the file may not exist yet; it can't set them anyway).
func sourceArgs(fs *flag.FlagSet, f *cliFlags, args []string, env envSource) (config.ConfigSource, string, bool) {
	args = config.RenameDeprecatedArgs(args)
	args, _, _ = config.ExtractAuxArgs(args)
	args, _, _ = config.RootVolumeArgs(args)
	_ = fs.Parse(args)
	if *f.showVersion || *f.printSchema {
		return config.ConfigSource{}, "", true
	}
	c := config.Default()
	_ = config.ApplyEnv(c, env.lookup)
	_ = f.apply(c)
	return c.ConfigSource, *f.path, false
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func osEnv() envSource { return envSource{lookup: os.LookupEnv, environ: os.Environ} }

// stateDir is gha-scaleset's: systemd's $STATE_DIRECTORY, else
// /var/lib/sandbox-adapter-gha if writable, else none (memory only).
func stateDir(env envSource, mkdir func(string, os.FileMode) error) string {
	if d, ok := env.lookup("STATE_DIRECTORY"); ok && d != "" {
		return d
	}
	if mkdir(defaultStateDir, 0o700) == nil {
		return defaultStateDir
	}
	return ""
}

// newLogger is gha-scaleset's: logLevel, logFormat text|json.
func newLogger(w io.Writer, level, format string) *slog.Logger {
	lvl := new(slog.LevelVar)
	_ = lvl.UnmarshalText([]byte(level))
	return levelLogger(w, lvl, format)
}

// levelLogger logs at lvl, which a config reload may change (logLevel is
// live).
func levelLogger(w io.Writer, lvl *slog.LevelVar, format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: lvl}
	if format == "json" {
		return slog.New(slog.NewJSONHandler(w, opts))
	}
	return slog.New(slog.NewTextHandler(w, opts))
}

// oneShot handles -version, -print-schema and -print-config; done = exit.
func oneShot(f *cliFlags, res *config.Resolved, out io.Writer) (done bool) {
	switch {
	case *f.showVersion:
		fmt.Fprintln(out, version)
	case *f.printSchema:
		_, _ = out.Write(config.Schema())
	case *f.printCfg:
		fmt.Fprint(out, config.Dump(res))
	default:
		return false
	}
	return true
}
