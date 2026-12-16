package main

import "strings"

// aliased reads every <prefix><X> also as <alias><X>, the alias winning
// (-instance runbox1: runbox 1.0's RUNBOX_<KEY> next to GHA_SCALESET_<KEY>,
// RUNBOX_ first as in 1.0).
func (e envSource) aliased(alias, prefix string) envSource {
	lookup, environ := e.lookup, e.environ
	return envSource{
		lookup: func(name string) (string, bool) {
			if rest, ok := strings.CutPrefix(name, prefix); ok {
				if v, ok := lookup(alias + rest); ok {
					return v, true
				}
			}
			return lookup(name)
		},
		environ: func() []string { return aliasEnviron(environ(), alias, prefix) },
	}
}

// aliasEnviron renames <alias><X>=v to <prefix><X>=v, dropping a
// <prefix><X> the alias also sets.
func aliasEnviron(env []string, alias, prefix string) []string {
	set := map[string]bool{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if rest, ok := strings.CutPrefix(k, alias); ok {
			set[prefix+rest] = true
		}
	}
	out := make([]string, 0, len(env))
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		if rest, ok := strings.CutPrefix(k, alias); ok {
			out = append(out, prefix+rest+"="+v)
		} else if !set[k] {
			out = append(out, kv)
		}
	}
	return out
}
