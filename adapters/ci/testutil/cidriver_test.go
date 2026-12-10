package testutil

import (
	"context"
	"testing"

	"github.com/bigbadbyte/runbox/adapters/ci/ci"
)

type settings map[string]string

func (s settings) Get(k string) string { return s[k] }
func (s settings) Set(k, v string)     { s[k] = v }

func TestTokenDriver(t *testing.T) {
	RegisterTokenDriver("zz-token")
	RegisterTokenDriver("zz-token") // second call: no duplicate panic
	d, err := ci.Get("zz-token")
	if err != nil {
		t.Fatal(err)
	}
	td := d.(TokenDriver)
	if td.Name() != "zz-token" || td.Image().Contract != "" || td.Image().Init != nil || td.Config().Options[0].Key != "token" {
		t.Fatal("driver surface")
	}
	if _, err := td.Open(context.Background(), ci.PoolSpec{}); err == nil {
		t.Fatal("open must fail")
	}
	s := settings{}
	if td.Finalize(s, nil) != nil || len(td.Validate(s)) != 1 {
		t.Fatal("empty token must be refused")
	}
	s["token"] = "t"
	if len(td.Validate(s)) != 0 || td.Credentials(s).Token != "t" {
		t.Fatal("token")
	}
}
