// Driver-owned config keys (RFC 002 Design 2): a CI driver that implements
// ci.Configurable adds its keys (GitHub: app.*, token) to the option table
// right after the scale-set keys. Their values live in Config.DriverValues;
// the YAML keys stay where they are (top level), so files, flags, env, the
// schema and -print-config do not change. The hooks run for a profile's own
// driver only.
package config

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"gopkg.in/yaml.v3"
)

var (
	driverMu sync.Mutex
	// driverOpts: the registered drivers' options, in registration order
	// (ci.Watch replays in name order, so the table order is stable).
	driverOpts     []option
	driverSections = map[string]string{}
)

func init() { ci.Watch(addDriverConfig) }

// addDriverConfig adds d's keys (if it has any) and rebuilds the table.
// Drivers register in init, before anything reads the config.
func addDriverConfig(d ci.Driver) {
	driverMu.Lock()
	defer driverMu.Unlock()
	if !knownDriver(d.Name()) {
		Drivers = append(Drivers, d.Name())
	}
	cd, ok := d.(ci.Configurable)
	if !ok {
		return
	}
	spec := cd.Config()
	for _, s := range spec.Options {
		if _, dup := optionByKey(s.Key); !dup { // two drivers may share a key
			driverOpts = append(driverOpts, driverOption(s))
		}
	}
	for k, v := range spec.Sections {
		driverSections[k] = v
	}
	options = buildOptions()
}

func driverOptions() []option { return driverOpts }

// sectionDescription: the schema description of a YAML section.
func sectionDescription(p string) string {
	if d, ok := sectionDesc[p]; ok {
		return d
	}
	return driverSections[p]
}

// driverOption: the table entry of one driver key.
func driverOption(s ci.OptionSpec) option {
	o := option{key: s.Key, kind: kString, def: s.Default, desc: s.Desc, pattern: s.Pattern, file: s.File}
	o.secret = s.Secret
	o.set = func(c *Config, v string) error { return c.setDriverValue(s.Key, v) }
	o.get = func(c *Config) string { return c.DriverValues[s.Key] }
	if s.Kind == ci.KindInt {
		o.kind = kInt
		o.set = func(c *Config, v string) error {
			n, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return fmt.Errorf("not an integer: %q", v)
			}
			return c.setDriverValue(s.Key, strconv.FormatInt(n, 10))
		}
		o.get = func(c *Config) string {
			if v, ok := c.DriverValues[s.Key]; ok {
				return v
			}
			return "0"
		}
	}
	return o
}

func (c *Config) setDriverValue(key, v string) error {
	if v == "" || v == "0" && isIntKey(key) {
		delete(c.DriverValues, key)
		return nil
	}
	if c.DriverValues == nil {
		c.DriverValues = map[string]string{}
	}
	c.DriverValues[key] = v
	return nil
}

func isIntKey(key string) bool {
	o, ok := optionByKey(key)
	return ok && o.kind == kInt
}

// isDriverKey: key is a driver option, below one, or a section holding one.
func isDriverKey(key string) bool {
	for _, o := range driverOptions() {
		if key == o.key || strings.HasPrefix(o.key, key+".") || strings.HasPrefix(key, o.key+".") {
			return true
		}
	}
	return false
}

// DriverValue returns a driver key's value in flag syntax ("" if unset; an
// int key reads "0").
func (c *Config) DriverValue(key string) string {
	if o, ok := optionByKey(key); ok {
		return o.get(c)
	}
	return ""
}

// SetDriverValue sets a driver key (flag syntax), as a flag would.
func (c *Config) SetDriverValue(key, v string) error {
	o, ok := optionByKey(key)
	if !ok || !isDriverKey(key) {
		return fmt.Errorf("%s: not a driver key", key)
	}
	return o.set(c, v)
}

// SecretFiles: the driver's root-only secret files this profile names (the
// unprivileged daemon gets their contents handed over).
func (c *Config) SecretFiles() []string {
	var out []string
	for _, o := range driverOptions() {
		if v := o.get(c); o.file && v != "" {
			out = append(out, v)
		}
	}
	return out
}

// resetDriverKeys zeroes every driver key at or below key (`app: ~`,
// `token: ~`); false if key is no driver key.
func (c *Config) resetDriverKeys(key string) bool {
	found := false
	for _, o := range driverOptions() {
		if o.key == key || strings.HasPrefix(o.key, key+".") {
			delete(c.DriverValues, o.key)
			found = true
		}
	}
	return found
}

// settings is ci.Settings over a profile's driver values.
type settings struct{ c *Config }

func (s settings) Get(key string) string { return s.c.DriverValue(key) }
func (s settings) Set(key, v string)     { _ = s.c.setDriverValue(key, v) }

func (c *Config) configurable() (ci.Configurable, bool) {
	d, err := ci.Get(c.Driver)
	if err != nil {
		return nil, false
	}
	cd, ok := d.(ci.Configurable)
	return cd, ok
}

func (c *Config) finalizeDriver(skipSecrets bool) error {
	cd, ok := c.configurable()
	if !ok || c.local {
		return nil
	}
	read := ReadFile
	if skipSecrets {
		read = nil
	}
	return cd.Finalize(settings{c}, read)
}

func (c *Config) validateDriver() []error {
	if cd, ok := c.configurable(); ok && !c.local {
		return cd.Validate(settings{c})
	}
	return nil
}

func (c *Config) credentials() ci.Credentials {
	if cd, ok := c.configurable(); ok {
		return cd.Credentials(settings{c})
	}
	return ci.Credentials{}
}

// absorbDriverKeys moves the top-level YAML keys the decoder had no field
// for (Rest) into DriverValues; any other key is an error, as before.
func (c *Config) absorbDriverKeys() error {
	rest := c.Rest
	c.Rest = nil
	for _, k := range sortedKeys(rest) {
		n := rest[k]
		if err := c.absorbNode(k, &n); err != nil {
			return err
		}
	}
	return nil
}

func (c *Config) absorbNode(key string, n *yaml.Node) error {
	if !isDriverKey(key) {
		return fmt.Errorf("line %d: field %s not found in type config.Config", n.Line, key)
	}
	switch {
	case n.Kind == yaml.ScalarNode && n.Tag == "!!null":
		c.resetDriverKeys(key)
		return nil
	case n.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if err := c.absorbNode(key+"."+n.Content[i].Value, n.Content[i+1]); err != nil {
				return err
			}
		}
		return nil
	}
	o, ok := optionByKey(key)
	if !ok || n.Kind != yaml.ScalarNode {
		return fmt.Errorf("line %d: %s: want a mapping", n.Line, key)
	}
	if err := o.set(c, n.Value); err != nil {
		return fmt.Errorf("line %d: %s: %w", n.Line, key, err)
	}
	return nil
}

func sortedKeys(m map[string]yaml.Node) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
