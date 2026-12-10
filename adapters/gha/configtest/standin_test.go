package configtest

import (
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
	"github.com/bigbadbyte/runbox/adapters/ci/testutil"
)

type settings map[string]string

func (s settings) Get(k string) string {
	if v, ok := s[k]; ok {
		return v
	}
	if k == "app.installationID" {
		return "0"
	}
	return ""
}
func (s settings) Set(k, v string) { s[k] = v }

const testKey = "-----BEGIN RSA PRIVATE KEY-----\nMII\n-----END RSA PRIVATE KEY-----\n"

// The generic config tests use testutil.AppDriver in place of the GitHub
// driver: it must have the same keys (kinds, secret, file, pattern) and
// give the same verdicts and messages.
func TestAppDriverMatchesGitHub(t *testing.T) {
	d, err := ci.Get("github")
	if err != nil {
		t.Fatal(err)
	}
	real := d.(ci.Configurable)
	stand := testutil.AppDriver{ID: "github"}
	strip := func(spec ci.ConfigSpec) []ci.OptionSpec {
		out := []ci.OptionSpec{}
		for _, o := range spec.Options {
			o.Desc = ""
			out = append(out, o)
		}
		return out
	}
	if !reflect.DeepEqual(strip(real.Config()), strip(stand.Config())) {
		t.Fatalf("keys differ:\n%+v\n%+v", strip(real.Config()), strip(stand.Config()))
	}
	read := func(p string) ([]byte, error) {
		if p == "/k" {
			return []byte(testKey), nil
		}
		return nil, errors.New("missing")
	}
	for i, s := range []settings{
		{}, {"token": "t"}, {"app.clientID": "Iv1"},
		{"app.clientID": "Iv1", "app.installationID": "7", "app.privateKeyFile": "/k"},
		{"app.clientID": "Iv1", "app.installationID": "7", "app.privateKey": testKey, "token": "t"},
		{"app.privateKeyFile": "/k", "app.privateKey": testKey}, {"app.privateKeyFile": "/nope"}, {"app.privateKey": "x"},
	} {
		a, b := cloneSettings(s), cloneSettings(s)
		if got, want := verdict(stand, a, read), verdict(real, b, read); got != want {
			t.Errorf("case %d: stand-in %q, github %q", i, got, want)
		}
		if !reflect.DeepEqual(a, b) {
			t.Errorf("case %d: settings %v vs %v", i, a, b)
		}
	}
}

func verdict(c ci.Configurable, s settings, read func(string) ([]byte, error)) string {
	if err := c.Finalize(s, read); err != nil {
		return "finalize: " + err.Error()
	}
	return fmt.Sprint(c.Validate(s), c.Credentials(s))
}

func cloneSettings(s settings) settings {
	out := settings{}
	for k, v := range s {
		out[k] = v
	}
	return out
}
