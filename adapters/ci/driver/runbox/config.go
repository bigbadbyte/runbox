package runbox

import (
	"errors"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

// keyToken is the pool's API token (scope pools:run); url is the server's
// base URL (the profile's url).
const keyToken = "token"

func (driver) Config() ci.ConfigSpec {
	return ci.ConfigSpec{Options: []ci.OptionSpec{
		{Key: keyToken, Secret: true, Desc: "API token: GitHub PAT (driver github) or a runbox server token with scope pools:run (driver runbox). " +
			"Prefer the env variable over the CLI."},
	}}
}

func (driver) Finalize(ci.Settings, func(string) ([]byte, error)) error { return nil }

func (driver) Validate(s ci.Settings) []error {
	if s.Get(keyToken) == "" {
		return []error{errors.New("token: a runbox server token with scope pools:run is required")}
	}
	return nil
}

func (driver) Credentials(s ci.Settings) ci.Credentials {
	return ci.Credentials{Token: s.Get(keyToken)}
}
