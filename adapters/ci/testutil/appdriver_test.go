package testutil

import (
	"context"
	"errors"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

type intSettings map[string]string

func (s intSettings) Get(k string) string {
	if v, ok := s[k]; ok {
		return v
	}
	if k == appInstID {
		return "0"
	}
	return ""
}
func (s intSettings) Set(k, v string) { s[k] = v }

const testKey = "-----BEGIN RSA PRIVATE KEY-----\nMII\n-----END RSA PRIVATE KEY-----\n"

func TestAppDriverSurface(t *testing.T) {
	RegisterAppDriver("zz-app")
	RegisterAppDriver("zz-app")
	d, err := ci.Get("zz-app")
	if err != nil {
		t.Fatal(err)
	}
	a := d.(AppDriver)
	if a.Name() != "zz-app" || a.Image().Contract != "" || a.Image().Init != nil || len(a.Config().Options) != 5 || a.Config().Sections["app"] == "" {
		t.Fatal("surface")
	}
	if _, err := a.Open(context.Background(), ci.PoolSpec{}); err == nil {
		t.Fatal("open must fail")
	}
}

func TestAppDriverFinalize(t *testing.T) {
	read := func(p string) ([]byte, error) {
		if p == "/k" {
			return []byte(testKey), nil
		}
		return nil, errors.New("missing")
	}
	s := intSettings{appKeyFile: "/k"}
	if err := (AppDriver{}).Finalize(s, read); err != nil || s[appKey] != testKey {
		t.Fatalf("file: %v", err)
	}
	s = intSettings{appKeyFile: "/k"}
	if err := (AppDriver{}).Finalize(s, nil); err != nil || s[appKey] != AppPlaceholderKey {
		t.Fatalf("no read: %v", err)
	}
	for name, s := range map[string]intSettings{
		"both":    {appKeyFile: "/k", appKey: testKey},
		"missing": {appKeyFile: "/nope"},
		"not pem": {appKey: "x"},
	} {
		if (AppDriver{}).Finalize(s, read) == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestAppDriverValidate(t *testing.T) {
	app := intSettings{appClientID: "Iv1", appInstID: "7", appKey: testKey}
	if len((AppDriver{}).Validate(app)) != 0 {
		t.Fatal("complete app refused")
	}
	if c := (AppDriver{}).Credentials(app); c != (ci.Credentials{AppID: "Iv1", InstallationID: 7, PrivateKey: testKey}) {
		t.Fatalf("%+v", c)
	}
	for name, s := range map[string]intSettings{
		"none":       {},
		"incomplete": {appClientID: "Iv1"},
		"both":       {appClientID: "Iv1", appInstID: "7", appKey: testKey, appToken: "t"},
	} {
		if len((AppDriver{}).Validate(s)) != 1 {
			t.Errorf("%s accepted", name)
		}
	}
}
