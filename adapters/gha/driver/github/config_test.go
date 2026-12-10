package github

import (
	"errors"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

type settings map[string]string

func (s settings) Get(k string) string {
	if v, ok := s[k]; ok {
		return v
	}
	if k == keyInstallationID {
		return "0"
	}
	return ""
}
func (s settings) Set(k, v string) { s[k] = v }

const testPEM = "-----BEGIN RSA PRIVATE KEY-----\nMII\n-----END RSA PRIVATE KEY-----\n"

func TestConfigSpec(t *testing.T) {
	spec := driver{}.Config()
	keys := []string{}
	for _, o := range spec.Options {
		keys = append(keys, o.Key)
	}
	if strings.Join(keys, ",") != "app.clientID,app.installationID,app.privateKeyFile,app.privateKey,token" || spec.Sections["app"] == "" {
		t.Fatalf("%v", keys)
	}
}

func TestFinalize(t *testing.T) {
	read := func(p string) ([]byte, error) {
		if p == "/k" {
			return []byte(testPEM), nil
		}
		return nil, errors.New("missing")
	}
	s := settings{keyPrivateKeyFile: "/k"}
	if err := (driver{}).Finalize(s, read); err != nil || s[keyPrivateKey] != testPEM {
		t.Fatalf("file: %v %q", err, s[keyPrivateKey])
	}
	s = settings{keyPrivateKeyFile: "/k"}
	if err := (driver{}).Finalize(s, nil); err != nil || s[keyPrivateKey] != placeholderKey {
		t.Fatalf("no read: %v", err)
	}
	for name, s := range map[string]settings{
		"both":        {keyPrivateKeyFile: "/k", keyPrivateKey: testPEM},
		"missing":     {keyPrivateKeyFile: "/nope"},
		"not testPEM": {keyPrivateKey: "x"},
	} {
		if err := (driver{}).Finalize(s, read); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestValidateCredentials(t *testing.T) {
	app := settings{keyClientID: "Iv1", keyInstallationID: "7", keyPrivateKey: testPEM}
	if errs := (driver{}).Validate(app); len(errs) != 0 {
		t.Fatal(errs)
	}
	c := driver{}.Credentials(app)
	if c != (ci.Credentials{AppID: "Iv1", InstallationID: 7, PrivateKey: testPEM}) {
		t.Fatalf("%+v", c)
	}
	for name, s := range map[string]settings{
		"none":       {},
		"incomplete": {keyClientID: "Iv1"},
		"both":       {keyClientID: "Iv1", keyInstallationID: "7", keyPrivateKey: testPEM, keyToken: "t"},
	} {
		if errs := (driver{}).Validate(s); len(errs) != 1 {
			t.Errorf("%s: %v", name, errs)
		}
	}
	if (driver{}).Credentials(settings{keyToken: "t"}).Token != "t" {
		t.Fatal("token")
	}
}
