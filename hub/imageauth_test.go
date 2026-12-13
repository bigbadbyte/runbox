package hub

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/bigbadbyte/runbox"
)

// start.imageAuth reaches the backend spec only: not Resolved, not List,
// and printing it never shows the password.
func TestCreateImageAuth(t *testing.T) {
	var got *[]sandbox.Spec
	f := newFixture(t, func(c *Config) {
		got = specs(c)
		c.Profiles["exec"].Overridable.Fields[keyImage] = Bound{Allow: []string{"reg.example/app:1"}}
	})
	j := execJob("a")
	j.Start.Image = "reg.example/app:1"
	j.Start.ImageAuth = &ImageAuth{Username: "bot", Password: "s3cret"}
	_, res, err := f.hub.Create(bg, "wisp", j)
	if err != nil {
		t.Fatal(err)
	}
	if a := (*got)[0].ImageAuth; a != (sandbox.RegistryAuth{Username: "bot", Password: "s3cret"}) {
		t.Fatalf("spec auth %v", a)
	}
	b, _ := json.Marshal(res)
	infos, _ := f.hub.List(bg, "wisp")
	b2, _ := json.Marshal(infos)
	sb, _ := json.Marshal((*got)[0])
	for _, s := range []string{string(b), string(b2), string(sb), fmt.Sprintf("%v %+v %#v", j, j, j), fmt.Sprint((*got)[0])} {
		if strings.Contains(s, "s3cret") {
			t.Fatalf("password leaked: %s", s)
		}
	}
	if s := fmt.Sprint(ImageAuth{}); s != "{}" {
		t.Fatal(s)
	}
}

func TestImageAuthErrors(t *testing.T) {
	j := execJob("a")
	j.Start.ImageAuth = &ImageAuth{Username: "u", Password: "p"}
	wantViolations(t, j.Validate(), "start.imageAuth")
	j.Start.Image = "img"
	j.Start.ImageAuth.Password = ""
	wantViolations(t, j.Validate(), "start.imageAuth")
	j.Start.ImageAuth.Password = "p"
	if err := j.Validate(); err != nil {
		t.Fatal(err)
	}
}
