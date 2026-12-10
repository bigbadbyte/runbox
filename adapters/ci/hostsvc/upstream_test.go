package hostsvc

import "testing"

func TestParseUpstream(t *testing.T) {
	for in, want := range map[string]string{
		" host ":       "host",
		"1.1.1.1":      "1.1.1.1:53",
		"9.9.9.9:5353": "9.9.9.9:5353",
	} {
		if got, err := ParseUpstream(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, bad := range []string{"dns.google", "::1", "2001:db8::1", "127.0.0.53", "0.0.0.0:53"} {
		if _, err := ParseUpstream(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestAAAAPolicy(t *testing.T) {
	if !AAAAPolicy("onlyIfNoA") || !AAAAPolicy("strip") || AAAAPolicy("nope") {
		t.Fatal("policies")
	}
}
