package jobvol

import "github.com/bigbadbyte/runbox/adapters/gha/config"

// FromConfig is gha-scaleset's jobVolumes: volumes.repo and
// volumes.workflow when enabled, with their mode (validated at load).
func FromConfig(c *config.Config) []Volume {
	var out []Volume
	for _, kind := range []string{config.VolRepo, config.VolWorkflow} {
		v := c.Volumes.Get(kind)
		if v.HostPath == "" {
			continue
		}
		perm, _ := config.ParseMode(v.Mode)
		out = append(out, Volume{Kind: kind, Base: v.HostPath, Mount: v.MountPath, ReadOnly: !perm.Write, NoExec: !perm.Exec})
	}
	return out
}
