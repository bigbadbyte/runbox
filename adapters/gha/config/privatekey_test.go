package config

import (
	"flag"
	"os"
	"strings"
	"testing"
)

const pem = "-----BEGIN RSA PRIVATE KEY-----\nMIIEinline\n-----END RSA PRIVATE KEY-----\n"

func TestInlinePrivateKeyYAML(t *testing.T) {
	body := "url: https://github.com/x\napp:\n  clientID: Iv1\n  installationID: 1\n  privateKey: |\n" +
		"    -----BEGIN RSA PRIVATE KEY-----\n    MIIEinline\n    -----END RSA PRIVATE KEY-----\n"
	c, err := Load(write(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.DriverValue("app.privateKey"), "MIIEinline") {
		t.Fatalf("inline key not loaded: %q", c.DriverValue("app.privateKey"))
	}
}

func TestInlinePrivateKeyEnvAndFlag(t *testing.T) {
	for _, via := range []string{"env", "flag"} {
		c := Default()
		c.URL = "https://github.com/x"
		mustSetDriver(t, c, "app.clientID", "Iv1")
		mustSetDriver(t, c, "app.installationID", "1")
		switch via {
		case "env":
			env := map[string]string{"GHA_SCALESET_APP_PRIVATEKEY": pem}
			if err := ApplyEnv(c, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
				t.Fatal(err)
			}
		case "flag":
			fs := flag.NewFlagSet("t", flag.ContinueOnError)
			apply := Flags(fs)
			if err := fs.Parse([]string{"--app.privateKey", pem}); err != nil {
				t.Fatal(err)
			}
			if err := apply(c); err != nil {
				t.Fatal(err)
			}
		}
		if err := c.Finalize(); err != nil {
			t.Fatalf("%s: %v", via, err)
		}
	}
}

func TestPrivateKeyFileAndInlineConflict(t *testing.T) {
	body := "url: https://github.com/x\napp: {clientID: Iv1, installationID: 1, privateKeyFile: KEY, privateKey: \"" +
		strings.ReplaceAll(pem, "\n", `\n`) + "\"}\n"
	if _, err := Load(write(t, body)); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("want conflict error, got %v", err)
	}
}

func TestPrivateKeyMustBePEM(t *testing.T) {
	body := "url: https://github.com/x\napp: {clientID: Iv1, installationID: 1, privateKey: not-a-key}\n"
	if _, err := Load(write(t, body)); err == nil || !strings.Contains(err.Error(), "PEM") {
		t.Fatalf("want PEM error, got %v", err)
	}
}

func TestProfileSwitchesFileToInline(t *testing.T) {
	inline := strings.ReplaceAll(pem, "\n", `\n`)
	body := `url: https://github.com/bigbadbyte
app: {clientID: Iv1.root, installationID: 1, privateKeyFile: KEY}
aux:
  gloss:
    url: https://github.com/gloss
    name: gloss-ci
    app: {installationID: 2, privateKeyFile: "", privateKey: "` + inline + `"}
`
	r, err := resolveFile(t, body, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := profile(t, r, "gloss")
	if !strings.Contains(g.DriverValue("app.privateKey"), "MIIEinline") || g.DriverValue("app.clientID") != "Iv1.root" {
		t.Fatalf("gloss app: %+v", g.DriverValues)
	}
	// inheriting the root file AND adding inline is a conflict
	bad := strings.Replace(body, `privateKeyFile: "", `, "", 1)
	if _, err := resolveFile(t, bad, nil, nil); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("want conflict for inherited file + inline, got %v", err)
	}
}

func TestPrivateKeyNeverPrinted(t *testing.T) {
	r, err := resolveFile(t, "url: https://github.com/x\napp: {clientID: Iv1, installationID: 1, privateKey: \""+
		strings.ReplaceAll(pem, "\n", `\n`)+"\"}\n", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := Dump(r)
	if strings.Contains(d, "MIIE") || strings.Contains(d, "PRIVATE KEY") || !strings.Contains(d, "app.privateKey=***") {
		t.Fatalf("key leaked or not masked:\n%s", d)
	}
	// also masked when loaded from a file
	r, _ = resolveFile(t, base, nil, nil)
	if d := Dump(r); strings.Contains(d, "BEGIN RSA") {
		t.Fatalf("file key leaked:\n%s", d)
	}
	_ = os.Getenv
}
