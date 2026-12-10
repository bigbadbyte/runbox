package testutil

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

// AppDriver is a stand-in CI driver with the GitHub driver's config keys
// (app.clientID, app.installationID, app.privateKeyFile, app.privateKey,
// token) and the same checks and messages. Generic packages (config) test
// with gha-scaleset's documents without linking the real driver; a test in
// adapters/gha (configtest) keeps the two in step. Open always fails.
type AppDriver struct{ ID string }

// RegisterAppDriver registers an AppDriver under name unless a driver of
// that name is registered already.
func RegisterAppDriver(name string) {
	if _, err := ci.Get(name); err != nil {
		ci.Register(AppDriver{ID: name})
	}
}

// AppPlaceholderKey stands in for a key file that must not be read
// (registry cache mode).
const AppPlaceholderKey = "-----BEGIN PRIVATE KEY-----\n(not read in registry cache mode)\n-----END PRIVATE KEY-----\n"

const (
	appClientID = "app.clientID"
	appInstID   = "app.installationID"
	appKeyFile  = "app.privateKeyFile"
	appKey      = "app.privateKey"
	appToken    = "token"
)

func (d AppDriver) Name() string          { return d.ID }
func (AppDriver) Image() ci.ImageContract { return ci.ImageContract{} }

func (AppDriver) Open(context.Context, ci.PoolSpec) (ci.Pool, error) {
	return nil, errors.New("testutil.AppDriver: no CI system")
}

func (AppDriver) Config() ci.ConfigSpec {
	return ci.ConfigSpec{
		Options: []ci.OptionSpec{
			{Key: appClientID, Desc: "App ID."},
			{Key: appInstID, Kind: ci.KindInt, Desc: "App installation ID."},
			{Key: appKeyFile, File: true, Pattern: "^(/.*)?$", Desc: "App private key file (PEM)."},
			{Key: appKey, Secret: true, Desc: "App private key inline (PEM)."},
			{Key: appToken, Secret: true, Desc: "Token instead of the App."},
		},
		Sections: map[string]string{"app": "App credentials."},
	}
}

func (AppDriver) Finalize(s ci.Settings, read func(string) ([]byte, error)) error {
	file, inline := s.Get(appKeyFile), s.Get(appKey)
	if file != "" && inline != "" {
		return errors.New("app: set either privateKeyFile or privateKey (inline), not both " +
			"(a profile inherits the root's; override the other one with \"\" to switch)")
	}
	switch {
	case file != "" && read == nil:
		inline = AppPlaceholderKey
	case file != "":
		k, err := read(file)
		if err != nil {
			return fmt.Errorf("read app private key: %w", err)
		}
		inline = string(k)
	}
	s.Set(appKey, inline)
	if inline != "" && !strings.Contains(inline, "PRIVATE KEY-----") {
		return errors.New("app: private key is not a PEM block (expected -----BEGIN ... PRIVATE KEY-----)")
	}
	return nil
}

func (AppDriver) Validate(s ci.Settings) []error {
	id, inst, key := s.Get(appClientID), s.Get(appInstID), s.Get(appKey)
	hasApp := id != "" || inst != "0" || s.Get(appKeyFile) != "" || key != ""
	token := s.Get(appToken)
	switch {
	case hasApp && (id == "" || inst == "0" || key == ""):
		return []error{errors.New("app: clientID, installationID and a private key (privateKeyFile or privateKey) are all required")}
	case !hasApp && token == "":
		return []error{errors.New("credentials: configure app (recommended) or token")}
	case hasApp && token != "":
		return []error{errors.New("credentials: both app and token are set; use one (a profile switching to a token clears the inherited App with `app: ~`)")}
	}
	return nil
}

func (AppDriver) Credentials(s ci.Settings) ci.Credentials {
	var inst int64
	_, _ = fmt.Sscan(s.Get(appInstID), &inst)
	return ci.Credentials{AppID: s.Get(appClientID), InstallationID: inst, PrivateKey: s.Get(appKey), Token: s.Get(appToken)}
}
