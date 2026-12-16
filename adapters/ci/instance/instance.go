// Package instance names everything the adapter shares with other programs
// on one host: container and unit prefixes, systemd slices, the host
// runners' user id block, firewall chains, the runner network and the
// adapter's own directories (RFC 002, "Host-isolation names").
//
// Default is the GitHub binary's set, unchanged from gha-scaleset 0.23.0
// and the adapter so far. Named gives a second install on the same host
// (a dev or test deployment, `-instance <name>`) its own set, so it never
// adopts, cleans up, firewalls or slices anything of the production one.
// Runbox1 (`-instance runbox1`) is runbox 1.0's set (RFC 012): a host
// upgraded from 1.0, and every fresh install, keeps those names.
package instance

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/bigbadbyte/runbox/uidslots"
)

// Instance is one install's host-wide names. The zero value is not valid;
// use Default or Named.
type Instance struct {
	Name           string         // "" for Default
	EnginePrefix   string         // container names (engine.Options.Prefix); "" = the engine's default
	KeepPrefix     string         // kept runner state: image <KeepPrefix>/<owner>.<key>, volumes <KeepPrefix>-...
	SliceBase      string         // runner slices <base>-runners.slice, <base>-runners-<profile>.slice
	HostUnitPrefix string         // host runners' systemd units
	UsernsBlock    uidslots.Block // host runners' user namespace ids (runner.sandbox.host.userns)
	HostDir        string         // runner.sandbox.host.dir default
	StageDir       string         // volume staging mounts
	StateDir       string         // state when systemd gives no $STATE_DIRECTORY
	RunDir         string         // runtime files when there is no state dir
	Chain          string         // firewall chains <Chain> and <Chain>-IN
	Network        string         // runner.network default
	NetLabel       string         // label on the runner network this install creates
	DNSControl     string         // dns.control default
	CacheControl   string         // registryCache.control default
	CacheDir       string         // registryCache.dir default
	MetricNS       string         // metric namespace; "" = the CI profile's
	LegacyMetricNS string         // metrics.legacyNames serves every family also under it (default on); "" = none
	EnvAlias       string         // config env prefix also read, winning over the profile's (RUNBOX_); "" = none
	NamePrefix     string         // runner names <NamePrefix><name>-; "" = the CI profile's
	// SwitchGuard: refuse to start while gha-scaleset's runners run (they
	// share Default's names). A named instance shares nothing, so it is off.
	SwitchGuard bool
}

// Default is the GitHub binary's set (gha-scaleset's names).
var Default = Instance{
	EnginePrefix:   "",
	KeepPrefix:     "gha-sticky",
	SliceBase:      "gha",
	HostUnitPrefix: "gha-host-runner-",
	UsernsBlock:    uidslots.Block{Owner: "gha-host-runners", Base: 0x70000000, Size: 65536, Slots: 64},
	HostDir:        "/var/lib/gha-host-runners",
	StageDir:       "/run/sandbox-adapter-gha/stage",
	StateDir:       "/var/lib/sandbox-adapter-gha",
	RunDir:         "/run/sandbox-adapter-gha",
	Chain:          "GHA-CI",
	Network:        "gha-ci",
	NetLabel:       "io.bbb.gha-scaleset.managed",
	DNSControl:     "/run/gha-dns/control.sock",
	CacheControl:   "/run/gha-registry-cache/control.sock",
	CacheDir:       "/srv/gha/registry-cache",
	SwitchGuard:    true,
}

// Runbox1Name selects Runbox1.
const Runbox1Name = "runbox1"

// Runbox1 is runbox 1.0's names (its brand package and defaults): slices
// runbox-runners*.slice, chains RUNBOX/RUNBOX-IN, user ids
// runbox-host-runners at 0x70000000 x 64, metrics runbox_*, runners rbx-*,
// sockets /run/runbox-{dns,registry-cache}/control.sock. 1.0's runners also
// carry gha-scaleset's managed label, and the adapter can't adopt them, so
// the switch guard stays on: stop 1.0 and let its runners finish first.
var Runbox1 = Instance{
	Name:           Runbox1Name,
	EnginePrefix:   "runbox-",
	KeepPrefix:     "runbox-sticky",
	SliceBase:      "runbox",
	HostUnitPrefix: "runbox-host-runner-",
	UsernsBlock:    uidslots.Block{Owner: "runbox-host-runners", Base: 0x70000000, Size: 65536, Slots: 64},
	HostDir:        "/var/lib/runbox-host-runners",
	StageDir:       "/run/runbox/stage",
	StateDir:       "/var/lib/runbox",
	RunDir:         "/run/runbox",
	Chain:          "RUNBOX",
	Network:        "runbox",
	NetLabel:       "io.github.bigbadbyte.runbox.managed",
	DNSControl:     "/run/runbox-dns/control.sock",
	CacheControl:   "/run/runbox-registry-cache/control.sock",
	CacheDir:       "/srv/runbox/registry-cache",
	MetricNS:       "runbox",
	LegacyMetricNS: "gha_scaleset",
	EnvAlias:       "RUNBOX_",
	NamePrefix:     "rbx-",
	SwitchGuard:    true,
}

// NamedBlock is a named instance's user id block: after gha-scaleset's
// (0x70000000) and wisp's (0x71000000) blocks, 16 slots. Every named
// instance uses it, so one host runs at most one named instance with
// runner.sandbox.host.userns (the subuid preflight refuses an overlap).
var NamedBlock = uidslots.Block{Base: 0x72000000, Size: 65536, Slots: 16}

var (
	validName = regexp.MustCompile(`^[a-z][a-z0-9]{0,11}$`)
	// reserved: names the production installs on a host already use.
	reserved = map[string]bool{"gha": true, "runbox": true, "rbx": true, "sandbox": true, "default": true}
)

// Named returns the set of install name; "" is Default. A name is 1-12
// lower-case letters and digits, starting with a letter (it becomes part of
// unit, slice, chain and container names; systemd nests slices by dashes).
func Named(name string) (Instance, error) {
	switch name {
	case "":
		return Default, nil
	case Runbox1Name:
		return Runbox1, nil
	}
	if !validName.MatchString(name) {
		return Instance{}, fmt.Errorf("instance %q: want 1-12 lower-case letters and digits, starting with a letter", name)
	}
	if reserved[name] {
		return Instance{}, fmt.Errorf("instance %q: reserved (a production install's names)", name)
	}
	b := NamedBlock
	b.Owner = name + "-host-runners"
	return Instance{
		Name:           name,
		EnginePrefix:   name + "-",
		KeepPrefix:     name + "-sticky",
		SliceBase:      name,
		HostUnitPrefix: name + "-host-runner-",
		UsernsBlock:    b,
		HostDir:        "/var/lib/" + name + "-host-runners",
		StageDir:       "/run/" + name + "/stage",
		StateDir:       "/var/lib/" + name,
		RunDir:         "/run/" + name,
		Chain:          strings.ToUpper(name) + "-CI",
		Network:        name + "-ci",
		NetLabel:       "io.bbb." + name + ".managed",
		DNSControl:     "/run/" + name + "-dns/control.sock",
		CacheControl:   "/run/" + name + "-registry-cache/control.sock",
		CacheDir:       "/srv/" + name + "/registry-cache",
	}, nil
}
