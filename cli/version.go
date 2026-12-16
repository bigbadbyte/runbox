package cli

import (
	"context"
	"fmt"

	"github.com/bigbadbyte/runbox/buildinfo"
)

// versionCmd is `runbox version` (also `runbox -version` / `--version`):
// buildinfo.Version.
type versionCmd struct{}

func (versionCmd) Name() string    { return "version" }
func (versionCmd) Summary() string { return "print the build's version" }

func (versionCmd) Run(_ context.Context, _ []string, io IO) int {
	fmt.Fprintln(io.Stdout, buildinfo.Version)
	return ExitOK
}
