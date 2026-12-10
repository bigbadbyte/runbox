package resources

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// DiskDir is a host directory holding part of a runner's disk usage.
type DiskDir struct {
	Mount string // label: "/" (writable layer) or "/var/lib/docker" (its own docker)
	Path  string
}

// Host finds a runner container's directories on the host (gha-scaleset
// cmd resmetrics.go). Most are readable by root only.
type Host struct {
	Cgroups          *Reader // the container's cgroup (its init's mountinfo)
	SysboxDocker     string  // Sysbox per-container /var/lib/docker
	DockerContainers string  // Docker's per-container config.v2.json
	DockerVolumes    string  // local volumes: <name>/_data
	Proc             string  // <pid>/mountinfo
}

// NewHost returns the host's paths.
func NewHost(r *Reader) *Host {
	return &Host{Cgroups: r, SysboxDocker: "/var/lib/sysbox/docker", DockerContainers: "/var/lib/docker/containers",
		DockerVolumes: "/var/lib/docker/volumes", Proc: "/proc"}
}

var reUpper = regexp.MustCompile(`upperdir=([^,]+)`)

// DiskDirs: the container's writable layer (overlay upperdir of its root,
// from its init's mountinfo) and its own /var/lib/docker (Sysbox's
// per-container dir, else the bind or volume mounted there).
func (h *Host) DiskDirs(id string) []DiskDir {
	var out []DiskDir
	if d := filepath.Join(h.SysboxDocker, id); dirExists(d) {
		out = append(out, DiskDir{Mount: "/var/lib/docker", Path: d})
	} else if d := h.mountSource(id, "/var/lib/docker"); d != "" {
		out = append(out, DiskDir{Mount: "/var/lib/docker", Path: d})
	}
	if up := h.upperDir(id); up != "" {
		out = append(out, DiskDir{Mount: "/", Path: up})
	}
	return out
}

// DockerDir is the runner's private Docker data on the host ("" = none).
func (h *Host) DockerDir(id string) string {
	for _, d := range h.DiskDirs(id) {
		if d.Mount == "/var/lib/docker" {
			return d.Path
		}
	}
	return ""
}

// DiskUsage sizes the runner's disk dirs, by mount.
func (h *Host) DiskUsage(id string) map[string]int64 {
	out := map[string]int64{}
	for _, d := range h.DiskDirs(id) {
		if n, err := DirSize(d.Path); err == nil {
			out[d.Mount] = n
		}
	}
	return out
}

// Nested lists the runner's nested containers.
func (h *Host) Nested(id string) ([]Nested, error) {
	d := h.DockerDir(id)
	if d == "" {
		return nil, nil
	}
	return ListNested(d)
}

// Name is the container's name from its Docker config ("" if unknown).
func (h *Host) Name(id string) string {
	var c struct{ Name string }
	if h.config(id, &c) != nil {
		return ""
	}
	return strings.TrimPrefix(c.Name, "/")
}

func (h *Host) config(id string, v any) error {
	b, err := os.ReadFile(filepath.Join(h.DockerContainers, id, "config.v2.json"))
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func dirExists(p string) bool { st, err := os.Stat(p); return err == nil && st.IsDir() }

// upperDir finds the root overlay upperdir via the container's cgroup procs.
func (h *Host) upperDir(id string) string {
	cg := h.Cgroups.CgroupDir(id)
	b, err := os.ReadFile(filepath.Join(cg, "init.scope", "cgroup.procs"))
	if err != nil {
		b, err = os.ReadFile(filepath.Join(cg, "cgroup.procs"))
	}
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(b)), "\n")
	pid, err := strconv.Atoi(first)
	if err != nil {
		return ""
	}
	mi, err := os.ReadFile(filepath.Join(h.Proc, strconv.Itoa(pid), "mountinfo"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(mi), "\n") {
		f := strings.Fields(line)
		if len(f) > 4 && f[4] == "/" && strings.Contains(line, " overlay ") {
			if m := reUpper.FindStringSubmatch(line); m != nil {
				return m[1]
			}
		}
	}
	return ""
}

// mountSource returns the host directory mounted at target inside the
// container (config.v2.json MountPoints): a bind's source, or a local
// volume's data dir; "" if none.
func (h *Host) mountSource(id, target string) string {
	var c struct {
		MountPoints map[string]struct{ Source, Destination, Type, Name, Driver string }
	}
	if h.config(id, &c) != nil {
		return ""
	}
	for _, m := range c.MountPoints {
		if m.Destination != target {
			continue
		}
		if dirExists(m.Source) {
			return m.Source
		}
		local := m.Driver == "" || m.Driver == "local"
		if v := filepath.Join(h.DockerVolumes, m.Name, "_data"); m.Type == "volume" && m.Name != "" && local && dirExists(v) {
			return v
		}
	}
	return ""
}
