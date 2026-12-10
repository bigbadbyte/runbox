package ci

// Driver-owned config keys (RFC 002 Design 2). A driver that needs settings
// of its own (GitHub: app.*, token) describes them with a Configurable and
// registers it with the config package (config.RegisterDriverConfig), which
// adds the keys to its table (flags, env, schema, help, -print-config) after
// the core scale-set keys and calls the hooks for profiles of that driver.
// The types here are plain specs, so ci never imports config.

// Option kinds a driver option may have.
const (
	KindString = "string"
	KindInt    = "int"
)

// OptionSpec declares one driver config key.
type OptionSpec struct {
	Key     string // dotted YAML key path, e.g. "app.clientID"
	Kind    string // KindString (default) or KindInt
	Default string // flag syntax; "" = none
	Desc    string // help text (GHA_SCALESET_ is replaced by the active env prefix)
	Secret  bool   // never printed by -print-config
	// File: the value is a path to a root-only secret file; it is handed to
	// the unprivileged daemon after the root phase.
	File    bool
	Pattern string // JSON Schema pattern for the value; "" = none
}

// ConfigSpec is a driver's config surface.
type ConfigSpec struct {
	Options []OptionSpec
	// Sections: description of each YAML section (first key part), for the schema.
	Sections map[string]string
}

// Settings are one profile's values of the driver options, in flag syntax
// (an int that was never set reads "0", a string "").
type Settings interface {
	Get(key string) string
	Set(key, value string)
}

// Configurable is a driver's config surface and the hooks that use it.
type Configurable interface {
	Config() ConfigSpec
	// Finalize derives values once a profile is resolved (e.g. reads a key
	// file). read is nil when secrets must not be read (registry cache mode).
	Finalize(s Settings, read func(path string) ([]byte, error)) error
	Validate(s Settings) []error
	Credentials(s Settings) Credentials
}
