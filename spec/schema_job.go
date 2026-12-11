package spec

import sandbox "github.com/bigbadbyte/runbox"

func jobSchema() schema {
	return schema{
		"name":              ref("scalar"),
		"runs-on":           anyOf(ref("stringOrList"), object(schema{"group": ref("scalar"), "labels": ref("stringOrList")})),
		"needs":             ref("stringOrList"),
		"if":                desc(ref("scalar"), "A condition; ${{ }} is optional."),
		"env":               ref("stringMap"),
		"defaults":          ref("defaults"),
		"container":         ref("container"),
		"services":          mapOf(ref("container")),
		"strategy":          strategySchema(),
		"timeout-minutes":   ref("number"),
		"continue-on-error": ref("bool"),
		"outputs":           ref("stringMap"),
		"steps":             listOf(ref("step")),
		"concurrency":       ref("concurrency"),
		"uses":              desc(schema{"type": "string"}, "A reusable workflow (instead of steps)."),
		"with":              ref("stringMap"),
		"secrets": desc(anyOf(
			desc(listOf(schema{"type": "string"}), "runbox: only these secrets reach the job."),
			desc(ref("stringMap"), "Secrets for the reusable workflow in uses."),
			desc(enum("inherit"), "Pass all secrets to the reusable workflow in uses."),
		), "A list is runbox's allow-list; a mapping or inherit goes with uses."),
		"permissions": ignoredSchema(whyPermissions),
		"environment": desc(anyOf(ref("scalar"), object(schema{"name": ref("scalar"), "url": ref("scalar")}, "name")),
			"A deployment environment: its protection rules gate the job; its scoped vars and secrets apply to it."),
		"resources": resourcesSchema(),
		"sandbox":   sandboxSchema(),
		"volumes":   desc(listOf(volumeSchema()), "runbox: named runbox volumes to mount."),
		"caches":    desc(listOf(cacheSchema()), "runbox: keyed caches restored before and saved after the job."),
		"retry":     ref("retry"),
		"queue":     queueSchema(),
	}
}

func stepSchema() schema {
	return schema{
		"id":                schema{"type": "string"},
		"name":              ref("scalar"),
		"if":                desc(ref("scalar"), "A condition; ${{ }} is optional."),
		"run":               ref("scalar"),
		"shell":             ref("scalar"),
		"working-directory": ref("scalar"),
		"uses":              desc(schema{"type": "string"}, "owner/repo[/path]@ref, ./path or docker://image."),
		"with":              ref("stringMap"),
		"env":               ref("stringMap"),
		"timeout-minutes":   ref("number"),
		"continue-on-error": ref("bool"),
		"retry":             ref("retry"),
	}
}

func containerSchema() schema {
	return object(schema{
		"image":       ref("scalar"),
		"env":         ref("stringMap"),
		"ports":       listOf(ref("scalar")),
		"volumes":     listOf(ref("scalar")),
		"options":     ref("scalar"),
		"credentials": ref("stringMap"),
	})
}

func strategySchema() schema {
	combos := anyOf(listOf(schema{"type": "object"}), ref("expr"))
	matrix := schema{
		"type": "object",
		"properties": schema{
			"include": combos,
			"exclude": combos,
			"from":    desc(ref("expr"), "runbox: an expression yielding the list of combinations."),
		},
		"additionalProperties": anyOf(schema{"type": "array"}, ref("expr")),
	}
	return object(schema{
		"matrix":       anyOf(matrix, ref("expr")),
		"fail-fast":    ref("bool"),
		"max-parallel": ref("number"),
	})
}

func positive() schema {
	return anyOf(schema{"type": "number", "exclusiveMinimum": 0}, ref("expr"))
}

func resourcesSchema() schema {
	return desc(object(schema{
		"cpus":     positive(),
		"memoryMB": positive(),
		"diskMB":   positive(),
	}), "runbox: what the job needs from the host.")
}

func sandboxSchema() schema {
	return desc(object(schema{
		"preset":  enum(sandbox.PresetNames()...),
		"backend": schema{"type": "string"},
	}), "runbox: the isolation preset and optionally the backend.")
}

func volumeSchema() schema {
	return object(schema{
		"name":     schema{"type": "string", "minLength": 1},
		"path":     schema{"type": "string", "minLength": 1},
		"readOnly": ref("bool"),
	}, "name", "path")
}

func cacheSchema() schema {
	return object(schema{
		"key":          schema{"type": "string", "minLength": 1},
		"paths":        ref("stringOrList"),
		"restore-keys": ref("stringOrList"),
	}, "key", "paths")
}

func retrySchema() schema {
	return desc(object(schema{
		"attempts": anyOf(schema{"type": "integer", "minimum": 1}, ref("expr")),
		"backoff":  desc(schema{"type": "string"}, "A Go duration, e.g. 10s."),
		"on": desc(anyOf(schema{"type": "integer", "minimum": 0, "maximum": 255},
			listOf(schema{"type": "integer", "minimum": 0, "maximum": 255})), "Exit codes; empty: any failure."),
	}), "runbox: re-run a failed job or step.")
}

func queueSchema() schema {
	return desc(object(schema{
		"priority":   ref("number"),
		"maxWaiting": anyOf(schema{"type": "number", "minimum": 0}, ref("expr")),
	}), "runbox: how waiting jobs are ordered.")
}

func inputSchema() schema {
	return object(schema{
		"type":               enum(sortedNames(inputTypes)...),
		"required":           ref("bool"),
		"default":            schema{},
		"options":            listOf(ref("scalar")),
		"description":        schema{"type": "string"},
		"deprecationMessage": schema{"type": "string"},
	})
}
