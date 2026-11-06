package config

import (
	"bytes"
	"encoding/json"
	"strings"
)

// SchemaID is the $id of the generated schema.
const SchemaID = "https://github.com/bigbadbyte/lib-devops/tools/gha-scaleset/config.schema.json"

// Schema returns the JSON Schema (draft 2020-12) for the YAML config file,
// generated from the option table. Commit it as config.schema.json; a test
// fails when the committed file drifts from the code.
func Schema() []byte {
	root := obj()
	root["$schema"] = "https://json-schema.org/draft/2020-12/schema"
	root["$id"] = SchemaID
	root["title"] = "gha-scaleset configuration"
	root["description"] = "Config file for gha-scaleset (GitHub Actions runner scale set on Docker + Sysbox). " +
		"Every key can also be set with --<dotted.key> on the CLI or GHA_SCALESET_<KEY> in the environment " +
		"(precedence: defaults < file < env < flags). url and either app.* or token are required, but may come from flags/env."
	for _, o := range options {
		parts := strings.Split(o.key, ".")
		node := root
		for _, p := range parts[:len(parts)-1] {
			props := node["properties"].(map[string]any)
			child, ok := props[p].(map[string]any)
			if !ok {
				child = obj()
				child["description"] = sectionDesc[p]
				props[p] = child
			}
			node = child
		}
		node["properties"].(map[string]any)[parts[len(parts)-1]] = o.schema()
	}
	// Profile shape: every non-global key, all optional (inherits from the root).
	profile := obj()
	profile["description"] = "Overrides for one aux profile. Any key omitted is inherited from the root."
	for _, o := range options {
		if o.rootOnly {
			continue
		}
		parts := strings.Split(o.key, ".")
		node := profile
		for _, p := range parts[:len(parts)-1] {
			props := node["properties"].(map[string]any)
			child, ok := props[p].(map[string]any)
			if !ok {
				child = obj()
				child["description"] = sectionDesc[p]
				props[p] = child
			}
			node = child
		}
		node["properties"].(map[string]any)[parts[len(parts)-1]] = o.schema()
	}
	root["$defs"] = map[string]any{
		"profile": profile, "volume": volumeSchema(false), "extraVolume": volumeSchema(true),
		"profileVolume": nullable(volumeSchema(false)), "profileExtraVolume": nullable(volumeSchema(true)),
	}
	if gw, ok := root["properties"].(map[string]any)["gateway"].(map[string]any); ok {
		gw["properties"].(map[string]any)["anonymous"] = map[string]any{
			"type": "object",
			"description": "Optional credentials the gateway uses ONLY for runners that have none for that registry (e.g. a Docker Hub account to raise anonymous pull limits). " +
				"Shared by every runner that pulls anonymously: use an account without private repositories. Off by default.",
			"additionalProperties": map[string]any{
				"type": "object", "additionalProperties": false, "required": []string{"usernameFile", "passwordFile"},
				"properties": map[string]any{
					"usernameFile": map[string]any{"type": "string", "pattern": "^/.+"},
					"passwordFile": map[string]any{"type": "string", "pattern": "^/.+"},
				},
			},
		}
	}
	root["properties"].(map[string]any)["volumes"] = volumesSchema("")
	profile["properties"].(map[string]any)["volumes"] = volumesSchema("profile")
	// In a profile, an explicit null (`key: ~`) resets an inherited value to its
	// default ("don't inherit"), e.g. `app: ~` to switch to a token.
	nullable(profile)
	profile["description"] = profile["description"].(string) + " An explicit null (key: ~) resets the inherited value instead, " +
		"e.g. app: ~ to use a token, labels: ~, volumes.<name>: ~ to drop a volume, volumes.<name>.<field>: ~."
	root["properties"].(map[string]any)["aux"] = map[string]any{
		"type": "object",
		"description": "Extra GitHub connections served by the same daemon (other orgs/repos/Apps/clients). " +
			"Each entry is a profile: one scale set + listener, with its values overriding the root for that profile only. " +
			"The root is the \"default\" profile and is active only when it has a url. " +
			"CLI: --aux.<profile>.<key>, env: GHA_SCALESET_AUX_<PROFILE>_<KEY>. " +
			"logLevel, logFormat, metrics.listen, runner.runtime and runner.network are global (root only). Root values are absolute limits: " +
			"a profile may only lower maxRunners, runner.cpus/memoryMB/pidsLimit/maxLifetime/idleTimeout and only raise " +
			"minRunners; all profiles together never exceed the root maxRunners, and the sum of profile minRunners must fit within it. " +
			"Profiles of different GitHub owners must not share volumes.shared.hostPath.",
		"propertyNames":        map[string]any{"pattern": profileNameRE.String(), "not": map[string]any{"const": DefaultProfile}},
		"additionalProperties": map[string]any{"$ref": "#/$defs/profile"},
	}
	// Note: "app needs clientID+installationID+privateKeyFile together" is NOT
	// expressed here: a file may legitimately set only part of app and inherit
	// the rest (aux from root, root from env/flags). The loader validates the
	// fully resolved profile instead.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep "<" and ">" readable in descriptions
	enc.SetIndent("", "  ")
	_ = enc.Encode(root)
	return buf.Bytes()
}

var sectionDesc = map[string]string{
	"app":      "GitHub App credentials (recommended). Set all three, or use token instead.",
	"runner":   "How each per-job runner container is created.",
	"gateway":  "Registry gateway (rfc GHA-006): caching pull-through for public and private images, one per host (root only). Runs as its own service (gha-scaleset gateway).",
	"storage":  "Cache size bound.",
	"eviction": "What the sweeper removes when the cache is above highWater.",
}

func volumeSchema(extra bool) map[string]any {
	v := obj()
	p := v["properties"].(map[string]any)
	p["hostPath"] = map[string]any{"type": "string", "pattern": "^(/.*)?$", "description": "Host path. Empty disables the volume."}
	p["mountPath"] = map[string]any{"type": "string", "pattern": "^/.+", "description": "Path inside the runner."}
	p["mode"] = map[string]any{"type": "string", "pattern": "^([0-7]|[-rwx]{1,3})$",
		"description": "Access: r, w, x letters or one octal digit (rwx/7, rx/5, r/4). Without w the mount is read-only, without x noexec. Read is required."}
	if extra {
		v["description"] = "Extra volume: any host path (dir, file, socket, device) bind-mounted as-is at container start. Default mode rx."
		p["mode"].(map[string]any)["default"] = "rx"
		p["unsafe"] = map[string]any{"type": "boolean", "default": false,
			"description": "Required to mount host paths that break isolation: docker/containerd sockets, /, /proc, /sys, /dev, /etc, /var/lib/docker, ..."}
		v["if"] = map[string]any{"required": []string{"hostPath"}, "properties": map[string]any{"hostPath": map[string]any{"minLength": 1}}}
		v["then"] = map[string]any{"required": []string{"mountPath"}}
	} else {
		v["description"] = "Managed volume (directory owned by uid 1001). Default mode rwx; nosuid,nodev always."
		p["mode"].(map[string]any)["default"] = "rwx"
	}
	return v
}

// volumesSchema builds the volumes map; defs selects "" (root) or "profile"
// (nullable entries and fields) variants of the volume definitions.
func volumesSchema(defs string) map[string]any {
	vol, extra := "#/$defs/volume", "#/$defs/extraVolume"
	if defs == "profile" {
		vol, extra = "#/$defs/profileVolume", "#/$defs/profileExtraVolume"
	}
	props := map[string]any{}
	desc := map[string]string{
		VolShared:   "Managed: one directory mounted into every runner of the profile (default /mnt/shared, $RUNNER_SHARED_DIR).",
		VolRepo:     "Managed: <hostPath>/<owner>/<repo>, attached per job when it starts (default /mnt/repo, $RUNNER_REPO_DIR).",
		VolWorkflow: "Managed: <hostPath>/<owner>/<repo>/<workflow file>, attached per job (default /mnt/workflow, $RUNNER_WORKFLOW_DIR).",
	}
	for _, n := range PredefinedVolumes {
		props[n] = map[string]any{"allOf": []any{map[string]any{"$ref": vol}}, "description": desc[n],
			"properties": map[string]any{"mountPath": map[string]any{"default": predefinedMount[n]}}}
	}
	return map[string]any{
		"type": "object",
		"description": "Named host mounts. shared, repo and workflow are predefined, managed volumes; any other name is an extra volume. " +
			"Profiles inherit every volume and may override single fields or add volumes. CLI: --volumes.<name>.<field>, env: GHA_SCALESET_VOLUMES_<NAME>_<FIELD>. " +
			"{profile: free override}",
		"properties":           props,
		"propertyNames":        map[string]any{"pattern": volumeNameRE.String()},
		"additionalProperties": map[string]any{"$ref": extra},
	}
}

// nullable lets every value in an object schema (recursively) be null, and the
// object itself too. Returns s for chaining.
func nullable(s map[string]any) map[string]any {
	if t, ok := s["type"].(string); ok {
		s["type"] = []any{t, "null"}
	}
	if props, ok := s["properties"].(map[string]any); ok {
		for _, v := range props {
			if m, ok := v.(map[string]any); ok {
				if _, typed := m["type"]; typed {
					nullable(m)
				} else if _, ok := m["allOf"]; ok { // volume entries: allOf $ref
					m["type"] = []any{"object", "null"}
				}
			}
		}
	}
	return s
}

func obj() map[string]any {
	return map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{}}
}

func (o option) schema() map[string]any {
	s := map[string]any{"description": o.desc + " " + o.profileRule()}
	switch o.kind {
	case kString:
		s["type"] = "string"
	case kInt:
		s["type"] = "integer"
	case kNumber:
		s["type"] = "number"
	case kDuration:
		s["type"] = "string"
		s["pattern"] = `^([0-9]+(\.[0-9]+)?(ns|us|µs|ms|s|m|h))+$`
	case kStringList:
		s["type"] = "array"
		s["items"] = map[string]any{"type": "string", "minLength": 1}
		s["uniqueItems"] = true
	case kBool:
		s["type"] = "boolean"
	}
	if o.def != "" {
		s["default"] = o.jsonDefault()
	}
	if len(o.enum) > 0 {
		s["enum"] = o.enum
	}
	if o.min != nil {
		s["minimum"] = *o.min
	}
	switch o.key {
	case "url":
		s["format"] = "uri"
		s["pattern"] = "^https?://"
		s["examples"] = []string{"https://github.com/bigbadbyte"}
	case "name":
		s["minLength"] = 1
		s["maxLength"] = 45
	case "app.privateKeyFile":
		s["pattern"] = "^(/.*)?$"
	case "runner.registryMirror":
		s["pattern"] = "^(https?://.+)?$"
	case "gateway.storage.limit":
		s["pattern"] = `^([0-9]+(\.[0-9]+)?\s*(B|K|KB|KiB|M|MB|MiB|G|GB|GiB|T|TB|TiB)?)?$`
		s["examples"] = []string{"50GiB", "512MiB"}
	case "gateway.control", "gateway.dir", "gateway.storage.image":
		s["pattern"] = "^(/.*)?$"
	}
	return s
}

func (o option) jsonDefault() any {
	c := &Config{}
	_ = o.set(c, o.def)
	switch o.kind {
	case kInt:
		var v int64
		_ = json.Unmarshal([]byte(o.def), &v)
		return v
	case kNumber:
		var v float64
		_ = json.Unmarshal([]byte(o.def), &v)
		return v
	case kStringList:
		if o.get(c) == "" {
			return []string{}
		}
		return strings.Split(o.get(c), ",")
	case kBool:
		return o.def == "true"
	}
	return o.def
}
