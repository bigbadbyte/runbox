package config

// KeyInfo describes one config key: for a binary's own checks of its
// examples and docs (adapters/gha/configtest).
type KeyInfo struct {
	Key      string
	RootOnly bool // not overridable per aux profile
	CLIOnly  bool // refused in a config file
	Secret   bool // never printed by -print-config
}

// Keys returns every config key in table order (core keys, then the
// registered drivers' keys).
func Keys() []KeyInfo {
	out := make([]KeyInfo, 0, len(options))
	for _, o := range options {
		out = append(out, KeyInfo{Key: o.key, RootOnly: o.rootOnly, CLIOnly: o.cliOnlyKey, Secret: o.secret})
	}
	return out
}

// VolumeFields returns the fields every volume has (volumes.<name>.<field>).
func VolumeFields() []string { return append([]string(nil), volumeFields...) }
