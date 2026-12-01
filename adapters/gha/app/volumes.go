package app

import (
	"fmt"
	"log/slog"
	"os"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/stage"
)

// RunnerUID and RunnerGID own the managed volume directories (the image's
// runner user; Sysbox ID-maps them).
const RunnerUID, RunnerGID = 1001, 1001

// SharedDirEnv tells the runner where volumes.shared is mounted.
const SharedDirEnv = "RUNNER_SHARED_DIR"

// StartVolumes are the mounts every runner gets at start and their env.
type StartVolumes struct {
	Mounts []sandbox.Mount
	Env    []string
}

// StartMounts is gha-scaleset's startMounts: the shared volume (managed:
// nosuid,nodev) and every extra volume, with mode and flags. Read-only
// alone is Docker's bind option; noexec, nosuid and nodev need a staging
// mount (st: stage.Host in the root phase, stage.Checker after it).
func StartMounts(p config.Profile, st stage.Stager) (StartVolumes, error) {
	var out StartVolumes
	add := func(name string, v config.Volume, managed bool) error {
		mo, err := v.Mount(managed && config.HostCapabilities().StagedMounts)
		if err != nil {
			return fmt.Errorf("volumes.%s: %w", name, err)
		}
		src := v.HostPath
		if mo.NoExec || mo.NoSuid || mo.NoDev {
			f := stage.Flags{ReadOnly: mo.ReadOnly, NoExec: mo.NoExec, NoSuid: mo.NoSuid, NoDev: mo.NoDev}
			if src, err = st.Stage(p.ID+"-"+name, v.HostPath, f); err != nil {
				return fmt.Errorf("volumes.%s: %w", name, err)
			}
		}
		out.Mounts = append(out.Mounts, sandbox.Mount{Source: src, Target: v.MountPath, ReadOnly: mo.ReadOnly})
		return nil
	}
	if v := p.Volumes.Shared(); v.HostPath != "" {
		if err := add(config.VolShared, v, true); err != nil {
			return out, err
		}
		out.Env = append(out.Env, SharedDirEnv+"="+v.MountPath)
	}
	for _, x := range p.Volumes.Extra() {
		if err := add(x.Name, x.Volume, false); err != nil {
			return out, err
		}
	}
	return out, nil
}

// CheckVolumeDirs is gha-scaleset's checkVolumeDirs: every configured
// volume's host dir must exist; unsafe volumes log a warning.
func CheckVolumeDirs(p config.Profile, log *slog.Logger) error {
	for _, name := range config.PredefinedVolumes {
		v := p.Volumes.Get(name)
		if v.HostPath == "" {
			continue
		}
		if st, err := os.Stat(v.HostPath); err != nil || !st.IsDir() {
			return fmt.Errorf("volumes.%s.hostPath %s must be an existing directory (owned by %d:%d)", name, v.HostPath, RunnerUID, RunnerGID)
		}
	}
	if caps := config.HostCapabilities(); !caps.StagedMounts && p.Volumes.Shared().HostPath != "" {
		log.Warn("volumes.shared is mounted WITHOUT nosuid,nodev on this OS (Linux-only hardening)", "os", caps.OS, "profile", p.ID)
	}
	for _, x := range p.Volumes.Extra() {
		if _, err := os.Stat(x.HostPath); err != nil {
			return fmt.Errorf("volumes.%s.hostPath: %w", x.Name, err)
		}
		if x.Unsafe {
			log.Warn("UNSAFE volume: runners get host access through it", "profile", p.ID, "volume", x.Name,
				"hostPath", x.HostPath, "mountPath", x.MountPath, "mode", x.Mode)
		}
	}
	return nil
}

// StageVolumes is the root phase's part: the staging mounts of every
// profile's start volumes, under a directory the unprivileged process can
// traverse (to check them) but not list.
func StageVolumes(res *config.Resolved, h stage.Stager, dir string) error {
	used := false
	for _, p := range res.Profiles {
		used = used || p.Volumes.Shared().HostPath != "" || len(p.Volumes.Extra()) > 0
	}
	if !used {
		return nil
	}
	if err := os.MkdirAll(dir, 0o711); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o711); err != nil {
		return err
	}
	for _, p := range res.Profiles {
		if _, err := StartMounts(p, h); err != nil {
			return err
		}
	}
	return nil
}
