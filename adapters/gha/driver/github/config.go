package github

import (
	"errors"
	"fmt"
	"strings"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

// The GitHub driver's own config keys (RFC 002 Design 2): a GitHub App or a
// token. Key paths, help texts and checks are gha-scaleset's.
const (
	keyClientID       = "app.clientID"
	keyInstallationID = "app.installationID"
	keyPrivateKeyFile = "app.privateKeyFile"
	keyPrivateKey     = "app.privateKey"
	keyToken          = "token"
)

// placeholderKey stands in for an App key file that must not be read
// (registry cache mode); validation treats the key as present.
const placeholderKey = "-----BEGIN PRIVATE KEY-----\n(not read in registry cache mode)\n-----END PRIVATE KEY-----\n"

func (driver) Config() ci.ConfigSpec {
	return ci.ConfigSpec{
		Options: []ci.OptionSpec{
			{Key: keyClientID, Desc: "GitHub App Client ID (Iv...) or numeric App ID. App needs Organization > Self-hosted runners: Read & write."},
			{Key: keyInstallationID, Kind: ci.KindInt, Desc: "GitHub App installation ID (number in the installation settings URL)."},
			{Key: keyPrivateKeyFile, File: true, Pattern: "^(/.*)?$",
				Desc: "Path to the GitHub App private key (PEM). Keep it root:root 0600."},
			{Key: keyPrivateKey, Secret: true, Desc: "GitHub App private key inline (PEM text), instead of app.privateKeyFile; set exactly one. " +
				"Prefer the file or env GHA_SCALESET_APP_PRIVATEKEY: inline keys end up in config backups, and on the CLI in the process list. " +
				"Never printed by -print-config."},
			{Key: keyToken, Secret: true, Desc: "Personal access token alternative to the GitHub App (not recommended). Prefer env GHA_SCALESET_TOKEN over the CLI."},
		},
		Sections: map[string]string{"app": "GitHub App credentials (recommended). Set all three, or use token instead."},
	}
}

// Finalize reads the App key file into app.privateKey and checks it is PEM.
// read == nil (registry cache mode): never read the key file.
func (driver) Finalize(s ci.Settings, read func(string) ([]byte, error)) error {
	file, inline := s.Get(keyPrivateKeyFile), s.Get(keyPrivateKey)
	if file != "" && inline != "" {
		return errors.New("app: set either privateKeyFile or privateKey (inline), not both " +
			"(a profile inherits the root's; override the other one with \"\" to switch)")
	}
	switch {
	case file != "" && read == nil:
		inline = placeholderKey
	case file != "":
		k, err := read(file)
		if err != nil {
			return fmt.Errorf("read app private key: %w", err)
		}
		inline = string(k)
	}
	s.Set(keyPrivateKey, inline)
	if inline != "" && !strings.Contains(inline, "PRIVATE KEY-----") {
		return errors.New("app: private key is not a PEM block (expected -----BEGIN ... PRIVATE KEY-----)")
	}
	return nil
}

// Validate: exactly one of a complete App or a token.
func (driver) Validate(s ci.Settings) []error {
	id, inst, key := s.Get(keyClientID), s.Get(keyInstallationID), s.Get(keyPrivateKey)
	hasApp := id != "" || inst != "0" || s.Get(keyPrivateKeyFile) != "" || key != ""
	token := s.Get(keyToken)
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

func (driver) Credentials(s ci.Settings) ci.Credentials {
	var inst int64
	_, _ = fmt.Sscan(s.Get(keyInstallationID), &inst)
	return ci.Credentials{AppID: s.Get(keyClientID), InstallationID: inst, PrivateKey: s.Get(keyPrivateKey), Token: s.Get(keyToken)}
}
