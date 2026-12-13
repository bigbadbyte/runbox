package hubrun

import (
	"fmt"
	"strings"

	"github.com/bigbadbyte/runbox/hub"
	"github.com/bigbadbyte/runbox/run/internal/eval"
	"github.com/bigbadbyte/runbox/spec"
	"github.com/bigbadbyte/runbox/spec/expr"
)

// volumeMounts maps runbox volumes: to hub mounts of the profile's host
// volumes by name (QUESTIONS.md Q42: bind mounts only).
func volumeMounts(vs []*spec.Volume, env *expr.Env) ([]hub.VolumeMount, error) {
	var out []hub.VolumeMount
	for i, v := range vs {
		p, err := eval.String(v.Path, env)
		if err != nil {
			return nil, fmt.Errorf("volumes[%d].path: %w", i, err)
		}
		ro, err := eval.OptBool(v.ReadOnly, env, false)
		if err != nil {
			return nil, fmt.Errorf("volumes[%d].readOnly: %w", i, err)
		}
		out = append(out, hub.VolumeMount{Volume: v.Name.Value, Path: p, ReadOnly: ro})
	}
	return out, nil
}

// containerMounts maps container or service volumes ("name:/path[:ro|rw]")
// to hub mounts. A host path or an anonymous volume is refused: the
// profile names the host directories a job may use.
func containerMounts(vs []spec.String, env *expr.Env) ([]hub.VolumeMount, error) {
	var out []hub.VolumeMount
	for _, s := range vs {
		v, err := eval.String(s, env)
		if err != nil {
			return nil, err
		}
		m, err := parseVolume(v)
		if err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	return out, nil
}

func parseVolume(v string) (hub.VolumeMount, error) {
	parts := strings.Split(v, ":")
	if len(parts) < 2 || len(parts) > 3 || strings.HasPrefix(parts[0], "/") || strings.HasPrefix(parts[0], ".") {
		return hub.VolumeMount{}, fmt.Errorf("%w: %q (use <profile volume>:<path>[:ro]; host paths come from the hub profile)", ErrUnsupported, v)
	}
	m := hub.VolumeMount{Volume: parts[0], Path: parts[1]}
	if len(parts) == 3 {
		switch parts[2] {
		case "ro":
			m.ReadOnly = true
		case "rw":
		default:
			return m, fmt.Errorf("%w: %q: mode %q (ro | rw)", ErrUnsupported, v, parts[2])
		}
	}
	return m, nil
}
