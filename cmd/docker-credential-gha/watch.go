package main

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// watch relays the runner's Docker logins to the registry cache without
// being Docker's credential store (rfc GHA-021): Docker keeps logins in its
// default plain form ("auths" in ~/.docker/config.json), readable by every
// tool and by containers that mount that config, and this loop sends new or
// changed logins to the registry cache and drops removed ones.
//
// A config with "credsStore"/"credHelpers" set by the job itself holds no
// plain auths: nothing is relayed then (pulls of private images go to the
// registry directly, as without the cache).

// login is one plain Docker login.
type login struct{ user, secret string }

// configPath is the Docker client config the runner's steps use.
func configPath() string {
	if d := os.Getenv("DOCKER_CONFIG"); d != "" {
		return filepath.Join(d, "config.json")
	}
	return filepath.Join(home(), ".docker", "config.json")
}

// watchedConfigs are the Docker configs a job's `docker login` can write:
// the runner's own (steps on the runner), and the job container's home
// (`container:` jobs: the runner mounts _work/_temp/_github_home there as
// /github/home and sets HOME to it).
func watchedConfigs() []string {
	return []string{configPath(), filepath.Join(home(), "_work", "_temp", "_github_home", ".docker", "config.json")}
}

// tempConfigGlob matches the actions runner's temporary `credentials:`
// configs (rfc GHA-030): ContainerOperationProvider.ContainerRegistryLogin
// creates _work/_temp/.docker_<GUID>, does `docker --config <dir> login`,
// pulls with the same --config, then deletes the directory.
func tempConfigGlob() string {
	return filepath.Join(home(), "_work", "_temp", ".docker_*", "config.json")
}

// watchAll watches every path until stop is closed. Each config is relayed
// on its own: the cache keeps one login per registry, the last one wins.
func watchAll(paths []string, stop <-chan struct{}) {
	done := make(chan struct{}, len(paths)+1)
	for _, p := range paths {
		go func() { watchLoop(p, stop); done <- struct{}{} }()
	}
	go func() { watchTemp(stop); done <- struct{}{} }()
	for i := 0; i < len(paths)+1; i++ {
		<-done
	}
}

// tempWatch is one temporary `credentials:` config's last successfully
// parsed state (kept while a rewrite makes the file briefly unreadable).
type tempWatch struct {
	logins map[string]login
	mod    time.Time
	size   int64
}

// update re-reads the config when it changed, keeping the last good state
// while a rewrite makes it briefly unreadable.
func (st *tempWatch) update(p string) {
	fi, err := os.Stat(p)
	if err != nil || (fi.ModTime() == st.mod && fi.Size() == st.size) {
		return
	}
	if cur, err := readLogins(p); err == nil {
		st.logins = cur
		st.mod, st.size = fi.ModTime(), fi.Size()
	}
}

// unionLogins merges the logins of all live temp configs into one set and
// forgets configs deleted after their container's pull.
func unionLogins(states map[string]*tempWatch, seen map[string]bool) map[string]login {
	cur := map[string]login{}
	for p, st := range states {
		if !seen[p] {
			delete(states, p)
			continue
		}
		for server, l := range st.logins {
			cur[server] = l
		}
	}
	return cur
}

// watchTemp relays logins from temporary `credentials:` configs. All temp
// configs together form ONE login set (the union of their auths): when a
// config is deleted after its container's pull, its logins are dropped only
// if no other config provides them, so the old job image's logout can't wipe
// the service image's fresh login for the same registry (rfc GHA-030).
func watchTemp(stop <-chan struct{}) {
	states := map[string]*tempWatch{}
	var prev map[string]login
	t := time.NewTicker(watchInterval)
	defer t.Stop()
	for {
		paths, _ := filepath.Glob(tempConfigGlob())
		seen := make(map[string]bool, len(paths))
		for _, p := range paths {
			seen[p] = true
			if states[p] == nil {
				states[p] = &tempWatch{size: -1}
			}
			states[p].update(p)
		}
		prev = relayChanges(prev, unionLogins(states, seen))
		select {
		case <-stop:
			return
		case <-t.C:
		}
	}
}

// readLogins parses the plain logins of a Docker config ("auths": base64
// user:password). Identity tokens are skipped (the cache needs basic auth).
func readLogins(path string) (map[string]login, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]login{}, nil
	}
	if err != nil {
		return nil, err
	}
	var cfg struct {
		Auths map[string]struct {
			Auth string `json:"auth"`
		} `json:"auths"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, err // half-written file: try again next round
	}
	out := map[string]login{}
	for server, a := range cfg.Auths {
		raw, err := base64.StdEncoding.DecodeString(a.Auth)
		if err != nil {
			continue
		}
		u, p, ok := strings.Cut(string(raw), ":")
		if ok && u != "" {
			out[server] = login{user: u, secret: p}
		}
	}
	return out, nil
}

// relayChanges relays what changed between prev and cur (by registry host);
// returns cur as the new baseline.
func relayChanges(prev, cur map[string]login) map[string]login {
	for server, l := range cur {
		if old, ok := prev[server]; !ok || old != l {
			logf("watch: login %s user=%s", hostOf(server), l.user)
			relay(http.MethodPost, "/_gha/creds", map[string]string{"registry": server, "username": l.user, "secret": l.secret})
		}
	}
	for server := range prev {
		if _, ok := cur[server]; !ok {
			logf("watch: logout %s", hostOf(server))
			relay(http.MethodDelete, "/_gha/creds/"+hostOf(server), nil)
		}
	}
	return cur
}

// watchInterval is how often the config is checked (a stat; parsed only on
// change). Short, because a job often pulls right after `docker login`: a
// pull before the relay goes to the registry directly (works, not cached).
var watchInterval = 200 * time.Millisecond

// watchLoop checks the config every watchInterval until stop is closed;
// only a changed file (size or mtime) is parsed.
func watchLoop(path string, stop <-chan struct{}) {
	prev := map[string]login{}
	var lastMod time.Time
	var lastSize int64 = -1
	t := time.NewTicker(watchInterval)
	defer t.Stop()
	for {
		if st, err := os.Stat(path); err == nil && (st.ModTime() != lastMod || st.Size() != lastSize) {
			if cur, err := readLogins(path); err == nil {
				prev = relayChanges(prev, cur)
				lastMod, lastSize = st.ModTime(), st.Size()
			}
		} else if errors.Is(err, os.ErrNotExist) && len(prev) > 0 {
			prev = relayChanges(prev, map[string]login{})
			lastSize = -1
		}
		select {
		case <-stop:
			return
		case <-t.C:
		}
	}
}
