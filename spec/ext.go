package spec

import (
	"strconv"
	"time"

	"gopkg.in/yaml.v3"

	sandbox "github.com/bigbadbyte/runbox"
)

// runbox extensions (RFC 003 design 2): typed, never a GitHub key's meaning.

func decodeResources(d *Decoder, n *yaml.Node) *Resources {
	r := &Resources{}
	pos := func(name string, f func(*Resources) **Number) func(*Decoder, *yaml.Node, *Resources) {
		return func(d *Decoder, v *yaml.Node, r *Resources) {
			num := d.Number(v, "resources."+name)
			if num.Expr == nil && num.Value <= 0 {
				d.Errorf(num.At, "resources.%s: must be > 0", name)
			}
			*f(r) = num
		}
	}
	decodeKeys(d, n, "resources", keys[*Resources]{
		"cpus":     pos("cpus", func(r *Resources) **Number { return &r.CPUs }),
		"memoryMB": pos("memoryMB", func(r *Resources) **Number { return &r.MemoryMB }),
		"diskMB":   pos("diskMB", func(r *Resources) **Number { return &r.DiskMB }),
	}, r)
	return r
}

func decodeSandbox(d *Decoder, n *yaml.Node) *Sandbox {
	s := &Sandbox{}
	decodeKeys(d, n, "sandbox", keys[*Sandbox]{
		"preset": func(d *Decoder, v *yaml.Node, s *Sandbox) {
			s.Preset = d.Literal(v, "sandbox.preset")
			if _, ok := sandbox.Preset(s.Preset.Value); !ok {
				d.Errorf(s.Preset.At, "sandbox.preset: unknown preset %q (known: %v)", s.Preset.Value, sandbox.PresetNames())
			}
		},
		"backend": func(d *Decoder, v *yaml.Node, s *Sandbox) { s.Backend = d.Literal(v, "sandbox.backend") },
	}, s)
	return s
}

func decodeVolumes(d *Decoder, n *yaml.Node) []*Volume {
	var out []*Volume
	d.Sequence(n, "volumes", false, func(it *yaml.Node) {
		v := &Volume{}
		decodeKeys(d, it, "volumes[]", keys[*Volume]{
			"name":     func(d *Decoder, n *yaml.Node, v *Volume) { v.Name = d.Literal(n, "volumes[].name") },
			"path":     func(d *Decoder, n *yaml.Node, v *Volume) { v.Path = d.String(n, "volumes[].path") },
			"readOnly": func(d *Decoder, n *yaml.Node, v *Volume) { v.ReadOnly = d.Bool(n, "volumes[].readOnly") },
		}, v)
		required(d, it, "volumes[]", map[string]String{"name": v.Name, "path": v.Path})
		out = append(out, v)
	})
	return out
}

func decodeCaches(d *Decoder, n *yaml.Node) []*Cache {
	var out []*Cache
	d.Sequence(n, "caches", false, func(it *yaml.Node) {
		c := &Cache{}
		decodeKeys(d, it, "caches[]", keys[*Cache]{
			"key":          func(d *Decoder, n *yaml.Node, c *Cache) { c.Key = d.String(n, "caches[].key") },
			"paths":        func(d *Decoder, n *yaml.Node, c *Cache) { c.Paths = d.Strings(n, "caches[].paths", true) },
			"restore-keys": func(d *Decoder, n *yaml.Node, c *Cache) { c.RestoreKeys = d.Strings(n, "caches[].restore-keys", true) },
		}, c)
		required(d, it, "caches[]", map[string]String{"key": c.Key})
		if len(c.Paths) == 0 && it.Kind == yaml.MappingNode {
			d.Errorf(d.Pos(it), "caches[]: needs paths")
		}
		out = append(out, c)
	})
	return out
}

// required reports the missing keys of a mapping item.
func required(d *Decoder, n *yaml.Node, what string, fields map[string]String) {
	if n.Kind != yaml.MappingNode {
		return
	}
	for _, k := range sortedNames(fields) {
		if fields[k].Value == "" {
			d.Errorf(d.Pos(n), "%s: needs %s", what, k)
		}
	}
}

func decodeRetry(d *Decoder, n *yaml.Node, what string) *Retry {
	r := &Retry{}
	decodeKeys(d, n, what, keys[*Retry]{
		"attempts": func(d *Decoder, v *yaml.Node, r *Retry) {
			r.Attempts = d.Number(v, what+".attempts")
			if r.Attempts.Expr == nil && (r.Attempts.Value < 1 || r.Attempts.Value != float64(int(r.Attempts.Value))) {
				d.Errorf(r.Attempts.At, "%s.attempts: want a whole number >= 1", what)
			}
		},
		"backoff": func(d *Decoder, v *yaml.Node, r *Retry) {
			r.Backoff = d.Literal(v, what+".backoff")
			if _, err := time.ParseDuration(r.Backoff.Value); err != nil {
				d.Errorf(r.Backoff.At, "%s.backoff: want a duration like 10s, got %q", what, r.Backoff.Value)
			}
		},
		"on": func(d *Decoder, v *yaml.Node, r *Retry) {
			d.Sequence(v, what+".on", true, func(it *yaml.Node) {
				c, err := strconv.Atoi(d.Literal(it, what+".on").Value)
				if err != nil || c < 0 || c > 255 {
					d.Errorf(d.Pos(it), "%s.on: want exit codes 0-255, got %q", what, it.Value)
				}
				r.On = append(r.On, c)
			})
		},
	}, r)
	return r
}

func decodeQueue(d *Decoder, n *yaml.Node) *Queue {
	q := &Queue{}
	decodeKeys(d, n, "queue", keys[*Queue]{
		"priority": func(d *Decoder, v *yaml.Node, q *Queue) { q.Priority = d.Number(v, "queue.priority") },
		"maxWaiting": func(d *Decoder, v *yaml.Node, q *Queue) {
			q.MaxWaiting = d.Number(v, "queue.maxWaiting")
			if q.MaxWaiting.Expr == nil && q.MaxWaiting.Value < 0 {
				d.Errorf(q.MaxWaiting.At, "queue.maxWaiting: must be >= 0")
			}
		},
	}, q)
	return q
}
