package main

import (
	"os"
	"testing"

	"github.com/bigbadbyte/lib-devops/tools/gha-scaleset/internal/testutil"
)

// The reload tests send SIGHUP to this process; a late one must not kill
// the test binary (testutil.CatchSIGHUP).
func TestMain(m *testing.M) {
	testutil.CatchSIGHUP()
	os.Exit(m.Run())
}
