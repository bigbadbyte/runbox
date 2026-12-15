// Command runbox is the full runbox command line for a server install
// (RFC 011): the core CLI with the hub runner (`-runner hub -config
// <config.yaml>`, Docker sandboxes) and the SQLite store linked in. The
// core module's cmd/runbox stays free of both.
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

	_ "github.com/bigbadbyte/runbox/adapters/ci/hubrunner"
	"github.com/bigbadbyte/runbox/cli"
	_ "github.com/bigbadbyte/runbox/control/store/sqlite"
)

var exit = os.Exit

func main() { exit(realMain(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }

func realMain(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return cli.Root().Run(ctx, args, cli.IO{Stdin: stdin, Stdout: stdout, Stderr: stderr})
}
