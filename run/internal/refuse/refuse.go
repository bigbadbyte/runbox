// Package refuse holds the job keys a runner may not honour. A runner
// refuses such a job instead of ignoring the key (PROJECT.md invariants:
// unsupported fields are rejected, never ignored; isolation is never
// weakened silently). Each runner lists the rules that apply to it.
package refuse

import (
	"errors"
	"fmt"

	"github.com/bigbadbyte/runbox/spec"
)

// ErrUnsupported: the job uses a key the runner can't honour.
var ErrUnsupported = errors.New("not supported by this runner")

// Rule is one key a runner may refuse.
type Rule struct {
	What string
	Has  func(*spec.Job) bool
}

// The rules runners pick from.
var (
	Services        = Rule{"services", func(j *spec.Job) bool { return len(j.Services) > 0 }}
	Container       = Rule{"container", func(j *spec.Job) bool { return j.Container != nil }}
	ContainerExtras = Rule{"container keys other than image", func(j *spec.Job) bool { return j.Container != nil && extras(j.Container) }}
	Volumes         = Rule{"volumes", func(j *spec.Job) bool { return len(j.Ext.Volumes) > 0 }}
	Caches          = Rule{"caches", func(j *spec.Job) bool { return len(j.Ext.Caches) > 0 }}
	Sandbox         = Rule{"sandbox", func(j *spec.Job) bool { return j.Ext.Sandbox != nil }}
	Preset          = Rule{"sandbox.preset (the hub profile sets the isolation)", func(j *spec.Job) bool {
		return j.Ext.Sandbox != nil && j.Ext.Sandbox.Preset.Value != ""
	}}
	Resources = Rule{"resources", func(j *spec.Job) bool { return j.Ext.Resources != nil }}
	Uses      = Rule{"reusable workflows (uses)", func(j *spec.Job) bool { return j.Uses.Value != "" }}
)

func extras(c *spec.Container) bool {
	return len(c.Env) > 0 || len(c.Ports) > 0 || len(c.Volumes) > 0 || c.Options.Value != "" || len(c.Credentials) > 0
}

// Check returns an ErrUnsupported error naming the runner and the first
// rule j breaks, or nil.
func Check(runner string, j *spec.Job, rules ...Rule) error {
	for _, r := range rules {
		if r.Has(j) {
			return fmt.Errorf("%w: runner %s, job %s: %s", ErrUnsupported, runner, j.ID, r.What)
		}
	}
	return nil
}
