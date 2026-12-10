package rundisk

import "github.com/bigbadbyte/runbox/adapters/ci/testutil"

// The test configs are written for driver: github (token: t); this package
// must not link the real driver, so a stand-in owns the token key.
func init() { testutil.RegisterTokenDriver("github") }
