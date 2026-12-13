package hubrun

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/bigbadbyte/runbox"
	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/exec"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// Service is one evaluated jobs.<id>.services entry.
type Service struct {
	Key       string
	Image     string
	Env       map[string]string
	Ports     []string // container ports; the job reaches each on 127.0.0.1
	Mounts    []hub.VolumeMount
	Auth      *hub.ImageAuth // pulls Image; never logged
	Resources *hub.Resources // from --cpus, --memory, --pids-limit
	Health    Health
}

// Health is the service's --health-* options (Docker's defaults when unset).
type Health struct {
	Cmd         string // run with sh -c in the service; "" = no wait
	Interval    time.Duration
	Timeout     time.Duration
	Retries     int
	StartPeriod time.Duration
}

// Started is a running service.
type Started struct {
	Key    string
	Handle hub.Handle
	Ports  []string
}

// Services runs a job's services (RFC 008 slice 4, QUESTIONS.md Q43). The
// default shares the job sandbox's network (NetworkServices).
type Services interface {
	// Start starts svcs for the job sandbox job (named name) and waits
	// until each is healthy. What it started is returned also on error.
	Start(ctx context.Context, job hub.Handle, name string, svcs []Service) ([]Started, error)
	// Stop removes what Start started.
	Stop(ctx context.Context, started []Started)
}

// servicesFor evaluates the job's services (sorted by key).
func servicesFor(in exec.Instance) ([]Service, error) {
	env := &expr.Env{Contexts: in.Contexts}
	var out []Service
	for _, key := range slices.Sorted(maps.Keys(in.Job.Services)) {
		s, err := serviceFor(key, in.Job.Services[key], env)
		if err != nil {
			return nil, fmt.Errorf("services.%s.%w", key, err)
		}
		out = append(out, s)
	}
	return out, nil
}

func serviceFor(key string, c *spec.Container, env *expr.Env) (Service, error) {
	s := Service{Key: key}
	if !sandbox.ValidHostName(key) {
		return s, fmt.Errorf("key: %q is not a host name", key)
	}
	var err error
	if s.Image, err = eval.String(c.Image, env); err != nil || s.Image == "" {
		return s, fmt.Errorf("image: %q %w", s.Image, err)
	}
	if s.Auth, err = imageAuth(c.Credentials, env); err != nil {
		return s, fmt.Errorf("credentials: %w", err)
	}
	if s.Env, err = eval.Map(c.Env, env); err != nil {
		return s, fmt.Errorf("env: %w", err)
	}
	if s.Mounts, err = containerMounts(c.Volumes, env); err != nil {
		return s, fmt.Errorf("volumes: %w", err)
	}
	if s.Ports, err = ports(c.Ports, env); err != nil {
		return s, fmt.Errorf("ports: %w", err)
	}
	opts, err := eval.String(c.Options, env)
	if err != nil {
		return s, fmt.Errorf("options: %w", err)
	}
	o, err := parseOptions(opts, healthOptions, resourceOptions)
	if err != nil {
		return s, fmt.Errorf("options: %w", err)
	}
	s.Health = o.Health
	if o.Res != (hub.Resources{}) {
		s.Resources = &o.Res
	}
	return s, nil
}

// ports takes "N", "N:N" or "N/tcp": the service shares the job's
// network, so a port can't be mapped to another one.
func ports(ps []spec.String, env *expr.Env) ([]string, error) {
	var out []string
	for _, p := range ps {
		v, err := eval.String(p, env)
		if err != nil {
			return nil, err
		}
		v, _, _ = strings.Cut(v, "/")
		host, ctr, mapped := strings.Cut(v, ":")
		if !mapped {
			ctr = host
		}
		if n, err := strconv.Atoi(ctr); err != nil || n < 1 || n > 65535 || host != ctr {
			return nil, fmt.Errorf("%w: %q (only the same port on both sides: services share the job's network)", ErrUnsupported, v)
		}
		out = append(out, ctr)
	}
	return out, nil
}

// hostsFor makes every service key resolve to the job's loopback.
func hostsFor(svcs []Service) []hub.Host {
	var out []hub.Host
	for _, s := range svcs {
		out = append(out, hub.Host{Name: s.Key, Addr: "127.0.0.1"})
	}
	return out
}

// withServices is contexts with job.services (GitHub's id, network, ports).
func withServices(contexts map[string]any, started []Started) map[string]any {
	if len(started) == 0 {
		return contexts
	}
	svcs := map[string]any{}
	for _, s := range started {
		ports := map[string]any{}
		for _, p := range s.Ports {
			ports[p] = p
		}
		svcs[s.Key] = map[string]any{"id": string(s.Handle), "network": "", "ports": ports}
	}
	out := maps.Clone(contexts)
	if out == nil {
		out = map[string]any{}
	}
	out["job"] = map[string]any{"services": svcs}
	return out
}
