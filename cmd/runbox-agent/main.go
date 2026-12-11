// Command runbox-agent runs one job's steps inside its box (RFC 004). It
// reads an agent.Input (JSON) on stdin and writes agent/v1 events (JSON
// lines) on stdout; the exit code is agent.ExitCode of the job's
// conclusion. `runbox-agent pack PATH...` writes the paths as one stream
// (run/pack) on stdout; `runbox-agent unpack PATH...` writes a stream from
// stdin into them: the hub runner moves caches with these (RFC 008). Build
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

// packCmd runs `pack` or `unpack` (false: args name neither).
func packCmd(args []string, stdin io.Reader, stdout, stderr io.Writer) (int, bool) {
	if len(args) == 0 || args[0] != "pack" && args[0] != "unpack" {
		return 0, false
	}
	var err error
	if args[0] == "pack" {
		err = pack.Pack(stdout, args[1:])
	} else {
		err = pack.Unpack(stdin, args[1:])
	}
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
	if in.Transfers {
		cfg.Transfers = agent.NewRemote(cfg.Sink, dec)
	}
	res := agent.Run(ctx, cfg, req)
	if res.Err != nil {
		fmt.Fprintln(stderr, "runbox-agent:", res.Err)
	}
	return agent.ExitCode(res.Conclusion)
}

func envMap(environ []string) map[string]string {
	out := make(map[string]string, len(environ))
	for _, kv := range environ {
		if k, v, ok := strings.Cut(kv, "="); ok {
			out[k] = v
		}
	}
	return out
}
