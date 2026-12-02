package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"golang.org/x/sys/unix"

	"github.com/bigbadbyte/runbox/adapters/gha/clonemgr"
	"github.com/bigbadbyte/runbox/adapters/gha/config"
	"github.com/bigbadbyte/runbox/adapters/gha/jobvol"
	"github.com/bigbadbyte/runbox/adapters/gha/privdrop"
	"github.com/bigbadbyte/runbox/adapters/gha/privhelper"
	"github.com/bigbadbyte/runbox/adapters/gha/resources"
	"github.com/bigbadbyte/runbox/adapters/gha/rundisk"
	"github.com/bigbadbyte/runbox/adapters/gha/scaler"
)

// Privilege separation (gha-scaleset `user:`, rfc GHA-009/026): started as
// root with `user:` set, the process re-runs itself as that user with no
// capability at all. The root parent stays to serve the per-job volume
// operations (privhelper) over a socket pair, fd 3 in the child.

// helperFD is the child's end of the socket pair (ExecServe's ExtraFiles[0]).
const helperFD = 3

// exitCode is the dropped child's exit status, passed on by the parent.
type exitCode int

func (c exitCode) Error() string { return fmt.Sprintf("unprivileged process exited with %d", int(c)) }

// privs are the privilege-drop parts of deps.
type privs struct {
	geteuid func() int                                                                                                    // nil = os.Geteuid
	isChild func() bool                                                                                                   // nil = privdrop.IsChild
	exec    func(user string, serve func(*os.File) error, onStart func(func(os.Signal) error), env []string) (int, error) // nil = privdrop.ExecWith
	helper  func() (privhelper.Caller, bool)                                                                              // the child's end; nil = fd 3 (once)
	mounter jobvol.Mounter                                                                                                // nil = jobvol.HostMounter
	fchown  func(*os.File, int, int) error                                                                                // reload doc; nil = File.Chown
	chown   func(string, int, int) error                                                                                  // nil = os.Chown
	self    func() (string, error)                                                                                        // nil = os.Executable
}

func (p privs) root() bool {
	if p.geteuid != nil {
		return p.geteuid() == 0
	}
	return os.Geteuid() == 0
}

func (p privs) child() bool {
	if p.isChild != nil {
		return p.isChild()
	}
	return privdrop.IsChild()
}

func (p privs) hostMounter() jobvol.Mounter {
	if p.mounter != nil {
		return p.mounter
	}
	return jobvol.HostMounter{}
}

// reachable refuses a binary the user can't execute (gha-scaleset
// binaryReachable): the child re-executes it as the user.
func (p privs) reachable(user string) error {
	self := p.self
	if self == nil {
		self = os.Executable
	}
	bin, err := self()
	if err != nil {
		return nil
	}
	if bad := unreachableFor(bin, user); bad != "" {
		return fmt.Errorf("privilege drop impossible: %s is not reachable for %s, blocked at %s (install it e.g. in /usr/local/bin)", bin, user, bad)
	}
	return nil
}

// dropPrivileges runs the unprivileged child and waits for it (done =
// true: its exit is this process's) when started as root with `user:`.
func dropPrivileges(ctx context.Context, res *config.Resolved, rs reloadSpec, d deps) (bool, error) {
	if res.User == "" || d.child() || !d.root() {
		return false, nil
	}
	if err := d.reachable(res.User); err != nil {
		return true, err
	}
	if err := setupDirs(res.User, stateDir(d.env, d.mkdir), d.privs); err != nil {
		return true, fmt.Errorf("state directory for %s: %w", res.User, err)
	}
	env, err := privdrop.HandoffEnv(handoffFiles(rs.cfgPath, res))
	if err != nil {
		return true, fmt.Errorf("read files for the unprivileged process: %w", err)
	}
	cm, err := cloneServer(res, d)
	if err != nil {
		return true, err
	}
	if cm != nil {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go cm.Run(ctx)
	}
	serve, err := helperServe(res, stateDir(d.env, d.mkdir), d, cm)
	if err != nil {
		return true, err
	}
	wctx, stopWatch := context.WithCancel(ctx)
	defer stopWatch()
	w, onStart := parentWatcher(wctx, res, rs, d)
	if w != nil {
		env = append(env, envDocFile+"="+w.docFile)
	}
	scrubSourceSecret()
	d.log.Info("dropping privileges", "user", res.User, "helper", serve != nil, "reload", w != nil)
	code, err := d.execFunc()(res.User, serve, onStart, env)
	return true, childResult(code, err, w, d.log)
}

// execFunc is d.exec, else privdrop.ExecWith.
func (d deps) execFunc() func(string, func(*os.File) error, func(func(os.Signal) error), []string) (int, error) {
	if d.exec != nil {
		return d.exec
	}
	return func(u string, s func(*os.File) error, on func(func(os.Signal) error), env []string) (int, error) {
		return privdrop.ExecWith(u, nil, s, on, env...)
	}
}

// childResult: the parent's exit for the child's: a restart the watcher
// asked for, else the child's exit code.
func childResult(code int, err error, w *parentWatch, log *slog.Logger) error {
	switch {
	case err != nil:
		return fmt.Errorf("privilege drop: %w", err)
	case w.restarting():
		log.Info("restarting for a config change (busy runners keep running and are adopted)")
		return exitCode(restartCode)
	case code != 0:
		return exitCode(code)
	}
	return nil
}

// helperServe is the root parent's side of the helper: the operations the
// profiles need (per-job volumes, runner disks, cloned volumes over cm,
// runtime host's root side), each routed by runner name prefix, or nil when
// none.
func helperServe(res *config.Resolved, state string, d deps, cm *clonemgr.Manager) (func(*os.File) error, error) {
	pol, vols, disks := storagePolicy(res, state, d)
	host := usesHostAny(res)
	if len(vols) == 0 && len(disks) == 0 && cm == nil && !host && res.MetricsListen == "" {
		return nil, nil
	}
	do := privhelper.Doers{Vols: vols, Disk: disks}
	if res.MetricsListen != "" {
		pol.Sandboxes, do.Res = sandboxPrefixes(res, d.prefix), resources.NewHost(cgroupReader)
	}
	if cm != nil {
		pol.Clones, do.Clones = clonemgr.Names(cm.Volumes()), cm
	}
	if host {
		l, err := hostLocal(res, d.stages(), d.privs)
		if err != nil {
			return nil, fmt.Errorf("runner.runtime host: %w", err)
		}
		pol.Host, do.Host = hostPolicy(res, d.prefix), l
	}
	return func(f *os.File) error { return privhelper.Serve(privhelper.NewConn(f), pol, do) }, nil
}

// storagePolicy: every profile's runner names, per-job volumes and disks.
func storagePolicy(res *config.Resolved, state string, d deps) (privhelper.Policy, jobvol.ByPrefix, rundisk.ByPrefix) {
	pol := privhelper.Policy{}
	vols, disks := jobvol.ByPrefix{}, rundisk.ByPrefix{}
	for _, p := range res.Profiles {
		pre := p.Run.NamePrefix
		pol.NamePrefix = append(pol.NamePrefix, pre)
		if set := (jobvol.Set{Vols: jobvol.FromConfig(p.Config), M: d.hostMounter()}); len(set.Vols) > 0 {
			vols[pre] = set
			pol.Kinds = mergeStr(pol.Kinds, set.Kinds())
		}
		if disk := rundisk.FromConfig(p.Config, state); disk.On() {
			disks[pre], pol.Disk = disk, true
		}
	}
	return pol, vols, disks
}

// mergeStr appends the items of b not in a.
func mergeStr(a, b []string) []string {
	for _, x := range b {
		if !containsStr(a, x) {
			a = append(a, x)
		}
	}
	return a
}

// handoffFiles are the root-only files the child gets the contents of:
// the config and every profile's App key and the image pull password.
func handoffFiles(cfgPath string, res *config.Resolved) []string {
	out := mergeStr(nil, []string{cfgPath})
	for _, p := range res.Profiles {
		out = mergeStr(out, []string{p.App.PrivateKeyFile, p.Run.ImageAuth.PasswordFile})
	}
	return slices.DeleteFunc(out, func(s string) bool { return s == "" })
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// setupDirs gives the user the state directory and the files an earlier
// root process left in it (gha-scaleset setupDirs).
func setupDirs(user, dir string, p privs) error {
	if dir == "" {
		return nil
	}
	uid, gid, _, err := privdrop.Target(user)
	if err != nil {
		return err
	}
	chown := p.chown
	if chown == nil {
		chown = os.Chown
	}
	if err := chown(dir, int(uid), int(gid)); err != nil {
		return err
	}
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		if !e.IsDir() {
			_ = chown(filepath.Join(dir, e.Name()), int(uid), int(gid))
		}
	}
	return nil
}

// jobVolumes is how this process does per-job volumes: through the root
// parent (dropped child), directly (root), or not at all (refused).
func jobVolumes(cfg *config.Config, d deps) (scaler.JobVolumes, error) {
	vols := jobvol.FromConfig(cfg)
	if len(vols) == 0 {
		return scaler.JobVolumes{}, nil
	}
	set := jobvol.Set{Vols: vols, M: d.hostMounter()}
	if d.child() {
		c, ok := d.openHelper()
		if !ok {
			return scaler.JobVolumes{}, errors.New("volumes.repo/workflow: no privilege helper on fd 3")
		}
		return scaler.JobVolumes{M: privhelper.Client{C: c}, Kinds: set.Kinds()}, nil
	}
	if !d.root() {
		return scaler.JobVolumes{}, errors.New("volumes.repo/workflow need root: start as root (with user: to run unprivileged)")
	}
	return scaler.JobVolumes{M: set, Kinds: set.Kinds()}, nil
}

// runnerDisk is how this process does the runners' capped disks: through
// the root parent (dropped child), directly (root), or not at all
// (refused); nil without a disk cap.
func runnerDisk(cfg *config.Config, state string, d deps) (rundisk.Manager, error) {
	disk := rundisk.FromConfig(cfg, state)
	if !disk.On() {
		return nil, nil
	}
	if state == "" {
		return nil, errors.New("runner.resources.max.diskMB needs a state directory (STATE_DIRECTORY or /var/lib/sandbox-adapter-gha)")
	}
	if d.child() {
		c, ok := d.openHelper()
		if !ok {
			return nil, errors.New("runner.resources.max.diskMB: no privilege helper on fd 3")
		}
		return privhelper.DiskClient{C: c}, nil
	}
	if !d.root() {
		return nil, errors.New("runner.resources.max.diskMB needs root (loop mounts): start as root (with user: to run unprivileged)")
	}
	return disk, nil
}

// openHelper is the child's end of the helper, shared by its users.
func (p privs) openHelper() (privhelper.Caller, bool) {
	if p.helper != nil {
		return p.helper()
	}
	return fd3()
}

// fd3 wraps fd 3 once, if the parent passed a socket there.
var fd3 = sync.OnceValues(func() (privhelper.Caller, bool) { return openHelperFD(helperFD) })

func openHelperFD(fd int) (privhelper.Caller, bool) {
	var st unix.Stat_t
	if unix.Fstat(fd, &st) != nil || st.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return nil, false
	}
	unix.CloseOnExec(fd) // never inherited by anything the adapter starts
	return privhelper.NewConn(privhelper.NewFile(fd, "privhelper")), true
}
