package config

import (
	"flag"
	"strings"
	"testing"
)

const gwBase = `url: https://github.com/bigbadbyte
app: {clientID: Iv1.x, installationID: 1, privateKeyFile: KEY}
`

func TestGatewayDefaultsAndRegistries(t *testing.T) {
	r, err := resolveFile(t, gwBase+`gateway: {enabled: true}
runner: {registries: [docker.io, ghcr.io]}
aux:
  acme:
    url: https://github.com/acme-corp
    runner: {registries: ~}
`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := r.Gateway
	if !g.Enabled || g.Listen != "10.213.0.1:5500" || g.Dir != "/srv/gha/cache" || g.Storage.Cap != "hard" ||
		g.Eviction.Strategy != "lru" || g.Eviction.HighWater != 90 || g.Eviction.LowWater != 80 {
		t.Fatalf("defaults: %+v", g)
	}
	if d := profile(t, r, "default"); strings.Join(d.Run.Registries, ",") != "docker.io,ghcr.io" {
		t.Fatalf("root registries: %v", d.Run.Registries)
	}
	if a := profile(t, r, "acme"); len(a.Run.Registries) != 0 {
		t.Fatalf("acme opted out with ~ but has %v", a.Run.Registries)
	}
}

func TestGatewayValidation(t *testing.T) {
	cases := map[string]string{
		"registries without gateway":  `runner: {registries: [ghcr.io]}`,
		"registries + registryMirror": "gateway: {enabled: true}\nrunner: {registries: [ghcr.io], registryMirror: 'http://10.213.0.1:5000'}",
		"bad registry name":           "gateway: {enabled: true}\nrunner: {registries: ['https://ghcr.io']}",
		"duplicate registry":          "gateway: {enabled: true}\nrunner: {registries: [ghcr.io, GHCR.io]}",
		"listen on all interfaces":    `gateway: {enabled: true, listen: "0.0.0.0:5500"}`,
		"listen not ip:port":          `gateway: {enabled: true, listen: "gateway:5500"}`,
		"relative dir":                `gateway: {enabled: true, dir: cache}`,
		"bad limit":                   `gateway: {enabled: true, storage: {limit: lots}}`,
		"bad cap":                     `gateway: {enabled: true, storage: {cap: maybe}}`,
		"image needs hard cap":        `gateway: {enabled: true, storage: {cap: soft, image: /srv/c.img}}`,
		"water marks":                 `gateway: {enabled: true, eviction: {highWater: 70, lowWater: 80}}`,
		"strategy":                    `gateway: {enabled: true, eviction: {strategy: random}}`,
		"bad exclude regex":           `gateway: {enabled: true, eviction: {exclude: ['(']}}`,
		"sweep too often":             `gateway: {enabled: true, eviction: {sweepInterval: 1s}}`,
		"anonymous without gateway":   `gateway: {anonymous: {docker.io: {usernameFile: /a, passwordFile: /b}}}`,
		"anonymous relative files":    `gateway: {enabled: true, anonymous: {docker.io: {usernameFile: a, passwordFile: b}}}`,
		"gateway key in a profile":    "gateway: {enabled: true}\naux:\n  acme:\n    url: https://github.com/acme\n    gateway: {enabled: false}",
	}
	for name, extra := range cases {
		if _, err := resolveFile(t, gwBase+extra+"\n", nil, nil); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	// valid: everything set
	if _, err := resolveFile(t, gwBase+`gateway:
  enabled: true
  listen: 10.213.0.1:5500
  storage: {limit: 80GiB, cap: hard, image: /srv/gha/cache.img, preallocate: true}
  eviction: {strategy: ttl, highWater: 95, lowWater: 60, sweepInterval: 1m, maxAge: 48h, exclude: ['^docker\.io/library/']}
  anonymous: {docker.io: {usernameFile: /etc/x/u, passwordFile: /etc/x/p}}
runner: {registries: [docker.io, 123456789012.dkr.ecr.eu-west-1.amazonaws.com, 10.0.0.5:5000]}
`, nil, nil); err != nil {
		t.Fatalf("valid gateway config rejected: %v", err)
	}
}

func TestGatewayViaFlagsAndEnv(t *testing.T) {
	c := Default()
	if err := LoadFile(c, write(t, gwBase)); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"GHA_SCALESET_GATEWAY_ENABLED": "true", "GHA_SCALESET_RUNNER_REGISTRIES": "ghcr.io,quay.io"}
	if err := ApplyEnv(c, func(k string) (string, bool) { v, ok := env[k]; return v, ok }); err != nil {
		t.Fatal(err)
	}
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	apply := Flags(fs)
	if err := fs.Parse([]string{"--gateway.storage.limit", "10GiB", "--gateway.eviction.strategy", "oldest"}); err != nil {
		t.Fatal(err)
	}
	if err := apply(c); err != nil {
		t.Fatal(err)
	}
	r, err := Resolve(c, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !r.Gateway.Enabled || r.Gateway.Storage.Limit != "10GiB" || r.Gateway.Eviction.Strategy != "oldest" ||
		strings.Join(profile(t, r, "default").Run.Registries, ",") != "ghcr.io,quay.io" {
		t.Fatalf("env/flags not applied: %+v %v", r.Gateway, profile(t, r, "default").Run.Registries)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"": 0, "1500": 1500, "50GiB": 50 << 30, "10G": 10e9, "512MiB": 512 << 20} {
		if got, err := ParseSize(in); err != nil || got != want {
			t.Errorf("ParseSize(%q) = %d, %v", in, got, err)
		}
	}
	if _, err := ParseSize("-1G"); err == nil {
		t.Error("negative size accepted")
	}
}

func TestResolveWithoutSecretsNeverReadsAppKey(t *testing.T) {
	c := Default()
	body := "url: https://github.com/bigbadbyte\napp: {clientID: Iv1.x, installationID: 1, privateKeyFile: /nonexistent/app.pem}\n" +
		"gateway: {enabled: true}\nrunner: {registries: [ghcr.io]}\n"
	if err := LoadFile(c, write(t, body)); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(c, nil, nil); err == nil {
		t.Fatal("daemon mode must fail on an unreadable key")
	}
	c = Default()
	_ = LoadFile(c, write(t, body))
	r, err := ResolveWithoutSecrets(c, nil, nil)
	if err != nil {
		t.Fatalf("gateway mode must not need the App key: %v", err)
	}
	if k := profile(t, r, "default").App.PrivateKey; strings.Contains(k, "BEGIN RSA") || !strings.Contains(k, "not read") {
		t.Fatalf("gateway mode got a key: %q", k)
	}
}
