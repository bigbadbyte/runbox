// Command runbox-agent runs one job's steps inside its box (RFC 004). It
// reads an agent.Input (JSON) on stdin and writes agent/v1 events (JSON
// lines) on stdout; the exit code is agent.ExitCode of the job's
// conclusion. Build it static (CGO_ENABLED=0): the executor bind-mounts it
// read-only into boxes of any image.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/bigbadbyte/runbox/run/actions"
	"github.com/bigbadbyte/runbox/run/agent"
)

var exit = os.Exit

func main() {
	exit(realMain(os.Stdin, os.Stdout, os.Stderr, os.Environ(), agent.OSHost{}))
}

func realMain(stdin io.Reader, stdout, stderr io.Writer, environ []string, host agent.Host) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	in, req, err := agent.ReadInput(stdin)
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
