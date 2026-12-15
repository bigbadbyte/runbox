package cli

import (
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/local"
)

// The built-in runners. "local" runs steps on this host with no sandbox:
// it is never a default, only used when named.
func init() {
	RegisterRunner("local", func(rc RunContext) (exec.Runner, error) {
		if rc.Untrusted {
			return nil, ErrUntrustedUnboxed
		}
		return local.New(local.Config{Workdir: rc.Workdir, BaseEnv: rc.Env, Secrets: rc.Secrets, Events: rc.Events,
			NoNative: rc.NoNative, Caches: rc.Caches, Artifacts: rc.Artifacts, RunID: rc.RunID}), nil
	})
}
