package config

import (
	"strings"
	"testing"
	"time"
)

const cloneVol = `volumes:
  docker:
    maxSize: 80GiB
    source:
      clone:
        uri: /srv/gha/docker
        maxSize: 50GiB
        refresh:
          when:
            - {repo: 'bigbadbyte/arx-.*', workflows: ['build\.ya?ml'], events: [push], result: succeeded}
          prepare:
            - {delete: ['tmp/.*']}
`

func TestCloneVolumeDefaults(t *testing.T) {
	path := write(t, volBase+cloneVol)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	cs := c.Volumes.Clone()
	if cs == nil || cs.Backend != "btrfs" || cs.URI != "/srv/gha/docker" || cs.Refresh.Interval.Duration != 10*time.Minute {
		t.Fatalf("defaults: %+v", cs)
	}
	if v := c.Volumes.Get(VolDocker); v.MountPath != DockerMountPath || v.Mode != "rwx" || v.MaxSize != "80GiB" {
		t.Fatalf("volume: %+v", v)
	}
	if cs.Refresh.Prepare[0].Type != "files" {
		t.Fatalf("prepare type default: %+v", cs.Refresh.Prepare)
	}
	if len(c.Volumes.Extra()) != 0 {
		t.Fatal("the docker volume is predefined, not an extra volume")
	}
	if !strings.Contains(Dump(mustResolve(t, path)), "volumes.docker.source.clone.uri=/srv/gha/docker") {
		t.Fatal("-print-config shows the clone source")
	}
}

func TestCloneVolumeValidation(t *testing.T) {
	for name, tc := range map[string]struct{ yaml, want string }{
		"plain hostPath":    {`volumes: {docker: {hostPath: /srv/d}}`, "configure it with source.clone"},
		"hostPath + clone":  {`volumes: {docker: {hostPath: /srv/d, source: {clone: {uri: /srv/c}}}}`, "exclusive"},
		"mountPath":         {`volumes: {docker: {mountPath: /var/lib/x, source: {clone: {uri: /srv/c}}}}`, "fixed at /var/lib/docker"},
		"relative uri":      {`volumes: {docker: {source: {clone: {uri: srv/c}}}}`, "absolute host directory"},
		"system uri":        {`volumes: {docker: {source: {clone: {uri: /var/lib/docker}}}}`, "not allowed"},
		"backend":           {`volumes: {docker: {source: {clone: {uri: /srv/c, backend: ext4}}}}`, "backend"},
		"sizes":             {`volumes: {docker: {maxSize: 10GiB, source: {clone: {uri: /srv/c, maxSize: 20GiB}}}}`, "must be smaller"},
		"bad size":          {`volumes: {docker: {maxSize: lots, source: {clone: {uri: /srv/c}}}}`, "maxSize"},
		"interval":          {`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {interval: 10s}}}}}`, "at least 1m"},
		"empty rule":        {`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {when: [{}]}}}}}`, "would match every job"},
		"bad ref regexp":    {`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {when: [{refs: ["refs/heads/("]}]}}}}}`, "missing closing"},
		"bad regexp":        {`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {when: [{repo: "("}]}}}}}`, "missing closing"},
		"prepare type":      {`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {prepare: [{type: docker}]}}}}}`, "not one of [files]"},
		"prepare empty":     {`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {prepare: [{type: files}]}}}}}`, "at least one path"},
		"clone on other":    {`volumes: {tools: {hostPath: /opt/t, mountPath: /opt/t, source: {clone: {uri: /srv/c}}}}`, "only volumes.docker"},
		"maxSize on other":  {`volumes: {tools: {hostPath: /opt/t, mountPath: /opt/t, maxSize: 1GiB}}`, "only for volumes.docker"},
		"overlapping hosts": {`volumes: {shared: {hostPath: /srv/gha}, docker: {source: {clone: {uri: /srv/gha/docker}}}}`, "must not contain each other"},
	} {
		_, err := Load(write(t, volBase+tc.yaml+"\n"))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestRefreshRuleMatches(t *testing.T) {
	r := RefreshRule{Repo: "bigbadbyte/arx-.*", Workflows: []string{`build\.ya?ml`}, Events: []string{"push"}, Result: "succeeded"}
	if !r.Matches("bigbadbyte/arx-nodes", "build.yml", "push", "succeeded") {
		t.Fatal("all fields match")
	}
	for _, f := range [][4]string{
		{"bigbadbyte/other", "build.yml", "push", "succeeded"},
		{"evil/bigbadbyte/arx-nodes", "build.yml", "push", "succeeded"}, // anchored
		{"bigbadbyte/arx-nodes", "build.yml.bak", "push", "succeeded"},  // anchored
		{"bigbadbyte/arx-nodes", "build.yml", "pull_request", "succeeded"},
		{"bigbadbyte/arx-nodes", "build.yml", "push", "failed"},
	} {
		if r.Matches(f[0], f[1], f[2], f[3]) {
			t.Errorf("must not match %v", f)
		}
	}
	if !(RefreshRule{Events: []string{"push"}}).Matches("any/repo", "any.yml", "push", "failed") {
		t.Fatal("unset fields match anything")
	}
}

// A profile inherits the root's cloned volume and may override one field;
// its copy is independent (no shared slices).
func TestCloneVolumeProfiles(t *testing.T) {
	r := mustResolve(t, write(t, volBase+cloneVol+`aux:
  big:
    url: https://github.com/bigbadbyte
    name: big
    volumes:
      docker: {maxSize: 120GiB}
`))
	var def, big VolumesConfig
	for _, p := range r.Profiles {
		switch p.ID {
		case DefaultProfile:
			def = p.Volumes
		case "big":
			big = p.Volumes
		}
	}
	if big.Get(VolDocker).MaxSize != "120GiB" || big.Clone() == nil || big.Clone().URI != "/srv/gha/docker" {
		t.Fatalf("profile: %+v %+v", big.Get(VolDocker), big.Clone())
	}
	big.Clone().Refresh.When[0].Repo = "changed"
	if def.Clone().Refresh.When[0].Repo == "changed" {
		t.Fatal("profiles must not share the root's rules")
	}
}

// mustResolve resolves the file c was loaded from (Load finalizes, which
// resolve does itself).
func mustResolve(t *testing.T, path string) *Resolved {
	t.Helper()
	c := Default()
	if err := LoadFile(c, path); err != nil {
		t.Fatal(err)
	}
	r, err := ResolveFor(CapabilitiesFor("linux"), c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestCloneVolumeExclusions(t *testing.T) {
	_, err := Load(write(t, volBase+cloneVol+"runner: {resources: {max: {diskMB: 10000}}}\n"))
	if err == nil || !strings.Contains(err.Error(), "both provide /var/lib/docker") {
		t.Fatalf("clone + disk cap: %v", err)
	}
}

// refs/protectedRef: anchored ref patterns, protected flag; fork runs never
// match a rule on refs.
func TestRefreshRuleRefs(t *testing.T) {
	yes := true
	r := RefreshRule{Repo: "org/app", Refs: []string{`refs/heads/(main|release/.+)`}, ProtectedRef: &yes}
	if !r.NeedsRef() || (RefreshRule{Repo: "x"}).NeedsRef() {
		t.Fatal("NeedsRef")
	}
	for _, c := range []struct {
		ref       string
		prot, frk bool
		want      bool
	}{
		{"refs/heads/main", true, false, true},
		{"refs/heads/release/1.2", true, false, true},
		{"refs/heads/main", false, false, false},       // not protected
		{"refs/heads/maintenance", true, false, false}, // anchored
		{"refs/heads/main", true, true, false},         // fork
		{"refs/tags/v1", true, false, false},
	} {
		if got := r.MatchesRef(c.ref, c.prot, c.frk); got != c.want {
			t.Errorf("%+v: got %v", c, got)
		}
	}
	if (RefreshRule{Repo: "org/app"}).MatchesRef("", false, true) != true {
		t.Fatal("a rule without ref fields ignores the ref facts")
	}
	_, err := Load(write(t, volBase+`volumes: {docker: {source: {clone: {uri: /srv/c, refresh: {when: [{refs: ['refs/heads/main'], protectedRef: true}]}}}}}
`))
	if err != nil {
		t.Fatalf("refs and protectedRef are valid: %v", err)
	}
}
