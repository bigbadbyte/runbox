package hostrun

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/bigbadbyte/lib-devops/libs/go/sandbox/hostrun/rootplan"
)

// usernsSetup: with a user namespace, add the mappings to cmd and return
// the spec pipe's write end (fd 3 in the child).
func usernsSetup(cmd *exec.Cmd, s rootplan.Spec) (*os.File, error) {
	u := s.Userns
	if u == nil {
		return nil, nil
	}
	cmd.SysProcAttr.Cloneflags |= syscall.CLONE_NEWUSER | syscall.CLONE_NEWNET
	m := []syscall.SysProcIDMap{{ContainerID: 0, HostID: u.UIDBase, Size: u.UIDSize}}
	cmd.SysProcAttr.UidMappings, cmd.SysProcAttr.GidMappings = m, m
	// Credential{0,0}: else the child runs as the overflow uid without
	// capabilities and every mount fails. setgroups: apt drops to _apt.
	cmd.SysProcAttr.Credential = &syscall.Credential{Uid: 0, Gid: 0}
	cmd.SysProcAttr.GidMappingsEnableSetgroups = true
	rd, wr, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.ExtraFiles = []*os.File{rd}
	return wr, nil
}

// prepareUserns: the parent (root in the initial user namespace) ID-maps
// the image lower, mounts the overlay root, moves the holder's interface
// into the child's network namespace, records the child's pid (root's
// file, outside the sandbox's root) and hands the child its spec (EOF
// without one: setup failed).
func prepareUserns(syncW *os.File, cmd *exec.Cmd, s rootplan.Spec, raw []byte, holderPid int) error {
	if syncW == nil {
		return nil
	}
	defer syncW.Close()
	for _, f := range cmd.ExtraFiles {
		_ = f.Close()
	}
	child := cmd.Process.Pid
	fail := func(err error) error {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return err
	}
	if err := parentOverlay(s, child); err != nil {
		return fail(fmt.Errorf("overlay (userns): %w", err))
	}
	if err := moveInterface(s, holderPid, child); err != nil {
		return fail(err)
	}
	dir := sandboxDirs{filepath.Dir(s.Root)}
	if err := os.WriteFile(dir.netpid(), []byte(strconv.Itoa(child)+"\n"), 0o600); err != nil {
		return fail(err)
	}
	if _, err := syncW.Write(raw); err != nil {
		return fail(fmt.Errorf("hand the spec to the sandbox: %w", err))
	}
	return nil
}

// moveInterface moves the holder's interface into the child's network
// namespace (the move flushes its address; the child re-adds it).
func moveInterface(s rootplan.Spec, holderPid, childPid int) error {
	if s.Net == nil || s.Net.If == "" {
		return errors.New("sandbox spec: userns without net fields")
	}
	out, err := hk.run("nsenter", "-t", strconv.Itoa(holderPid), "-n", "ip", "link", "set", s.Net.If, "netns", strconv.Itoa(childPid))
	if err != nil {
		return fmt.Errorf("move the holder's %s into the sandbox's netns: %w: %s", s.Net.If, err, out)
	}
	return nil
}

// parentOverlay: ID-map the image lower to the child's user namespace and
// mount the overlay root (the child sees it through shared propagation).
func parentOverlay(s rootplan.Spec, pid int) error {
	d := sandboxDirs{filepath.Dir(s.Root)}
	lower, err := os.ReadFile(d.lower())
	if err != nil {
		return fmt.Errorf("lower path: %w", err)
	}
	ns, err := os.Open(fmt.Sprintf("%s/%d/ns/user", procRoot, pid))
	if err != nil {
		return err
	}
	defer ns.Close()
	if err := os.MkdirAll(d.idlower(), 0o700); err != nil {
		return err
	}
	if err := hk.idmapLower(strings.TrimSpace(string(lower)), int(ns.Fd()), d.idlower()); err != nil {
		return fmt.Errorf("idmap: %w", err)
	}
	opts := "lowerdir=" + d.idlower() + ",upperdir=" + d.upper() + ",workdir=" + d.work()
	if err := hk.mount("overlay", s.Root, "overlay", 0, opts); err != nil {
		return fmt.Errorf("overlay: %w", err)
	}
	return nil
}

// usernsChildSetup: the network the parent moved in, resolv.conf and
// hostname in the overlay the parent mounted.
func usernsChildSetup(s rootplan.Spec) error {
	if err := netSetup(s); err != nil {
		return err
	}
	if s.ResolvConf != "" {
		_ = os.WriteFile(filepath.Join(s.Root, "etc", "resolv.conf"), []byte(s.ResolvConf), 0o644)
	}
	return os.WriteFile(filepath.Join(s.Root, "etc", "hostname"), []byte(s.Hostname+"\n"), 0o644)
}

// netSetup configures the interface the parent moved in: own namespace,
// so the sandbox has NET_ADMIN over it (its dockerd's iptables work).
func netSetup(s rootplan.Spec) error {
	if s.Net == nil || s.Net.If == "" {
		return errors.New("sandbox spec: userns without net fields")
	}
	for _, c := range [][]string{
		{"ip", "link", "set", "lo", "up"},
		{"ip", "addr", "add", s.Net.IP + "/" + strconv.Itoa(s.Net.PrefixLen), "dev", s.Net.If},
		{"ip", "link", "set", s.Net.If, "up"},
		{"ip", "route", "add", "default", "via", s.Net.GW},
	} {
		if out, err := hk.run(c[0], c[1:]...); err != nil {
			return fmt.Errorf("net setup %v: %w: %s", c, err, out)
		}
	}
	return nil
}
