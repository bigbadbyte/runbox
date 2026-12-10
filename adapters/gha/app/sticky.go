package app

import (
	"context"
	"strings"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
)

// KeepPrefix names the kept runner state (runner.sticky), as gha-scaleset:
// image gha-sticky/<owner>.<key>:latest, volumes gha-sticky-<owner>.<key>-<name>.
// A named install sets its own (RFC 002).
var KeepPrefix = "gha-sticky"

// StickyKey is gha-scaleset's sticky key of the profile's scale set
// (runtime.OwnerKey, then StickyName): "<profile>_<name>", lowercase.
func StickyKey(profile, scaleSet string) string {
	return strings.ToLower(strings.NewReplacer("/", "_", ":", "_").Replace(profile + "/" + scaleSet))
}

// Keep is the kept state of profile id's runners (config c): none unless
// runner.sticky.enabled.
// Docker data lives in the named volume "docker" unless the capped disk
// (diskRoot) holds /var/lib/docker, as in gha-scaleset.
func Keep(id string, c *config.Config, diskRoot string) sandbox.Keep {
	if !c.Run.Sticky.Enabled {
		return sandbox.Keep{}
	}
	k := sandbox.Keep{Key: StickyKey(id, c.Name)}
	if diskRoot == "" {
		k.Volumes = []sandbox.KeepVolume{{Name: "docker", Target: "/var/lib/docker"}}
	}
	return k
}

// Resetter drops kept state (engine.Backend.Reset).
type Resetter interface {
	Reset(ctx context.Context, owner string, k sandbox.Keep) error
}

// ResetKept is the scaler's ResetKept for profile id: nil unless sticky. It drops
// the kept image and the "docker" volume whether or not the disk cap is on
// (gha-scaleset resets both ways).
func ResetKept(id string, c *config.Config, r Resetter) func(context.Context) error {
	k := Keep(id, c, "")
	if k.Key == "" {
		return nil
	}
	return func(ctx context.Context) error { return r.Reset(ctx, NamesOf(id).Owner, k) }
}
