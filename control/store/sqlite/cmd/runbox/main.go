// Command runbox is the runbox command line with the SQLite store linked
// in (`runbox server start -store sqlite:<path>`); the core module's
// cmd/runbox stays free of the SQLite dependency.
package main

import (
	"context"
	"io"
	"os"
	"os/signal"
	"syscall"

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
