// Command runbox-agent runs one job's steps inside its box (RFC 004). It
// reads an agent.Input (JSON) on stdin and writes agent/v1 events (JSON
// lines) on stdout; the exit code is agent.ExitCode of the job's
// conclusion. `runbox-agent pack PATH...` writes the paths as one stream
// (run/pack) on stdout; `runbox-agent unpack PATH...` writes a stream from
// stdin into them; `runbox-agent pack-files ROOT` packs the files named on
// stdin (NUL-separated, relative to ROOT) as one path: the hub runner moves
// caches and artifacts with these (RFC 008). Build
// it static (CGO_ENABLED=0): the executor bind-mounts it
// read-only into boxes of any image.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/bigbadbyte/runbox/buildinfo"
	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/pack"
)

var exit = os.Exit

func main() {
	if code, ok := packCmd(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); ok {
		exit(code)
		return
	}
	exit(realMain(os.Stdin, os.Stdout, os.Stderr, os.Environ(), agent.OSHost{}))
}

// packCmds are the stream commands: pack PATH..., unpack PATH...,
// pack-files ROOT (the files relative to ROOT on stdin, NUL-separated);
// also version / -version / --version (buildinfo.Version).
var packCmds = map[string]func(args []string, stdin io.Reader, stdout io.Writer) error{
	"version":   printVersion,
	"-version":  printVersion,
	"--version": printVersion,
	"pack":      func(args []string, _ io.Reader, stdout io.Writer) error { return pack.Pack(stdout, args) },
	"unpack":    func(args []string, stdin io.Reader, _ io.Writer) error { return pack.Unpack(stdin, args) },
	"pack-files": func(args []string, stdin io.Reader, stdout io.Writer) error {
		if len(args) != 1 {
			return errors.New("pack-files: want ROOT")
		}
		b, err := io.ReadAll(stdin)
		if err != nil {
			return err
		}
		var files []string
		for _, f := range strings.Split(string(b), "\x00") {
			if f != "" {
				files = append(files, f)
			}
		}
		return pack.PackFiles(stdout, args[0], files)
	},
}

func printVersion(_ []string, _ io.Reader, stdout io.Writer) error {
	_, err := fmt.Fprintln(stdout, buildinfo.Version)
	return err
}

// packCmd runs a stream command (false: args name none).
func packCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	if len(args) == 0 || packCmds[args[0]] == nil {
		return 0, false
	}
	err := packCmds[args[0]](args[1:], stdin, stdout)
	switch {
	case errors.Is(err, pack.ErrEmpty):
		return agent.ExitNothing, true
	case err != nil:
		fmt.Fprintln(stderr, "runbox-agent:", err)
		return agent.ExitFailure, true
	}
	return agent.ExitSuccess, true
}

func realMain(stdin io.Reader, stdout, stderr io.Writer, environ []string, host agent.Host) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dec := json.NewDecoder(stdin)
	in, req, err := agent.DecodeInput(dec)
	if err != nil {
		fmt.Fprintln(stderr, "runbox-agent:", err)
		return agent.ExitBadInput
	}
	env := envMap(environ)
	if env["PATH"] == "" {
		env["PATH"] = DefaultPath
	}
	src, base := actions.FromEnv(env)
	cfg := agent.Config{
		Host:     host,
		Sink:     agent.NewJSONSink(stdout),
		Workdir:  in.Workdir,
		BaseEnv:  base,
		Secrets:  in.Secrets,
		Actions:  src,
		Mask:     []string{env[actions.EnvToken]},
		NoNative: in.NoNative,
	}
	if len(in.Stores) > 0 {
		cfg.Transfers = agent.NewRemote(cfg.Sink, dec, in.Stores)
	}
	res := agent.Run(ctx, cfg, req)
	if res.Err != nil {
		fmt.Fprintln(stderr, "runbox-agent:", res.Err)
	}
	return agent.ExitCode(res.Conclusion)
}

// DefaultPath is the agent's PATH when its environment has none (a backend
// whose exec does not keep the image's).
const DefaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

func envMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}
