package testutil

import (
	"context"
	"errors"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

// TokenDriver is a CI driver whose only config key is a secret `token`, for
// tests of generic packages that load configs written for a CI system
// without linking its real driver. Open always fails.
type TokenDriver struct{ ID string }

// RegisterTokenDriver registers a TokenDriver under name unless a driver of
// that name is registered already (e.g. the real one, linked by the test).
func RegisterTokenDriver(name string) {
	if _, err := ci.Get(name); err != nil {
		ci.Register(TokenDriver{ID: name})
	}
}

func (d TokenDriver) Name() string          { return d.ID }
func (TokenDriver) Image() ci.ImageContract { return ci.ImageContract{} }

func (TokenDriver) Open(context.Context, ci.PoolSpec) (ci.Pool, error) {
	return nil, errors.New("testutil.TokenDriver: no CI system")
}

func (TokenDriver) Config() ci.ConfigSpec {
	return ci.ConfigSpec{Options: []ci.OptionSpec{{Key: "token", Secret: true, Desc: "Test CI token."}}}
}

func (TokenDriver) Finalize(ci.Settings, func(string) ([]byte, error)) error { return nil }

func (TokenDriver) Validate(s ci.Settings) []error {
	if s.Get("token") == "" {
		return []error{errors.New("credentials: token required")}
	}
	return nil
}

func (TokenDriver) Credentials(s ci.Settings) ci.Credentials {
	return ci.Credentials{Token: s.Get("token")}
}
