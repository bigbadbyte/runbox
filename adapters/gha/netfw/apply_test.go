package netfw

import (
	"errors"
	"strings"
	"sync"
	"testing"
)

// fakeIPT is a minimal in-memory iptables (chains of rule strings).
type fakeIPT struct {
	mu     sync.Mutex
	chains map[string][]string
	log    []string
	// unfiltered records any moment the bridge had no jump to a populated chain
	gaps      int
	installed bool
}

func newFake() *fakeIPT {
	return &fakeIPT{chains: map[string][]string{"DOCKER-USER": nil, "INPUT": {"-j ts-input"}}}
}

func (f *fakeIPT) run(args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, strings.Join(args, " "))
	defer f.checkGap()
	switch args[0] {
	case "-N":
		if _, ok := f.chains[args[1]]; ok {
			return "", errors.New("exists")
		}
		f.chains[args[1]] = nil
	case "-F":
		if _, ok := f.chains[args[1]]; !ok {
			return "", errors.New("no chain")
		}
		f.chains[args[1]] = nil
	case "-X":
		delete(f.chains, args[1])
	case "-A":
		f.chains[args[1]] = append(f.chains[args[1]], strings.Join(args[2:], " "))
	case "-I":
		f.chains[args[1]] = append([]string{strings.Join(args[3:], " ")}, f.chains[args[1]]...)
	case "-D", "-C":
		r := strings.Join(args[2:], " ")
		for i, x := range f.chains[args[1]] {
			if x == r {
				if args[0] == "-D" {
					f.chains[args[1]] = append(f.chains[args[1]][:i:i], f.chains[args[1]][i+1:]...)
				}
				return "", nil
			}
		}
		return "", errors.New("no rule")
	case "-S":
		c, ok := f.chains[args[1]]
		if !ok {
			return "", errors.New("no chain")
		}
		out := "-N " + args[1] + "\n"
		for _, r := range c {
			out += "-A " + args[1] + " " + r + "\n"
		}
		return out, nil
	}
	return "", nil
}

// checkGap: once installed, DOCKER-USER must always jump to a chain with blocking rules.
func (f *fakeIPT) checkGap() {
	for _, r := range f.chains["DOCKER-USER"] {
		if strings.HasPrefix(r, "-i br-gha-ci -j ") {
			target := strings.TrimPrefix(r, "-i br-gha-ci -j ")
			for _, x := range f.chains[target] {
				if strings.Contains(x, "-j REJECT") {
					return
				}
			}
		}
	}
	if f.installed {
		f.gaps++
	}
}

func TestApplyIdempotentAndCheck(t *testing.T) {
	h, _ := Detect(bbb())
	fw, host, jumps := Rules(h, nil, TCP(5500))
	f := newFake()
	if err := Apply(f.run, fw, host, jumps); err != nil {
		t.Fatal(err)
	}
	if err := Check(f.run, fw, host, jumps); err != nil {
		t.Fatal(err)
	}
	f.installed = true
	// re-apply with an allow entry: never unfiltered meanwhile, one jump each
	al, _ := ParseAllowList([]string{"10.20.0.15:5443"}, h.Subnet)
	fw2, host2, _ := Rules(h, al, TCP(5500))
	if err := Apply(f.run, fw2, host2, jumps); err != nil {
		t.Fatal(err)
	}
	if f.gaps != 0 {
		t.Fatalf("bridge was unfiltered during re-apply (%d steps)", f.gaps)
	}
	if n := strings.Count(strings.Join(f.chains["DOCKER-USER"], "\n"), "GHA-CI"); n != 1 {
		t.Fatalf("DOCKER-USER jumps: %v", f.chains["DOCKER-USER"])
	}
	if _, ok := f.chains["GHA-CI-NEW"]; ok {
		t.Fatal("temporary chain left behind")
	}
	if f.chains["INPUT"][len(f.chains["INPUT"])-1] != "-j ts-input" {
		t.Fatalf("unrelated INPUT rules disturbed: %v", f.chains["INPUT"])
	}
	if err := Check(f.run, fw2, host2, jumps); err != nil {
		t.Fatal(err)
	}
	if err := Check(f.run, fw, host, jumps); err == nil {
		t.Fatal("check must notice the rules differ")
	}
}

func TestNormalizeIptablesOutput(t *testing.T) {
	got := normalize("-A GHA-CI -d 213.136.95.10/32 -p udp -m udp --dport 53 -j RETURN")
	want := normalize("-A GHA-CI -d 213.136.95.10 -p udp --dport 53 -j RETURN")
	if got != want {
		t.Fatalf("%s != %s", got, want)
	}
	if normalize("-A X -m conntrack --ctstate RELATED,ESTABLISHED -j RETURN") != normalize("-A X -m conntrack --ctstate ESTABLISHED,RELATED -j RETURN") {
		t.Fatal("ctstate order")
	}
}

// Drift check (rfc GHA-018): rules another daemon removed are reported.
func TestMissing(t *testing.T) {
	h, _ := Detect(bbb())
	dns := []HostPort{{Port: 53, Proto: "tcp"}, {Port: 53, Proto: "udp"}}
	fw, host, jumps := Rules(h, nil, append(TCP(5500), dns...))
	f := newFake()
	if err := Apply(f.run, fw, host, jumps); err != nil {
		t.Fatal(err)
	}
	want := []Rule{HostPortRule(h.Gateway, dns[0]), HostPortRule(h.Gateway, dns[1])}
	if m, err := Missing(f.run, want); err != nil || len(m) != 0 {
		t.Fatalf("installed rules reported missing: %v %v", m, err)
	}
	// a daemon without dns.enabled rewrites the chain
	fw2, host2, _ := Rules(h, nil, TCP(5500))
	if err := Apply(f.run, fw2, host2, jumps); err != nil {
		t.Fatal(err)
	}
	if m, err := Missing(f.run, want); err != nil || len(m) != 2 {
		t.Fatalf("both dns rules gone, got %v %v", m, err)
	}
	if m, err := Missing(f.run, nil); m != nil || err != nil {
		t.Fatal("nothing wanted, nothing missing")
	}
	// unreadable chain (unprivileged daemon, chain gone): unknown, not missing
	f.chains = map[string][]string{}
	if m, err := Missing(f.run, want); err == nil || m != nil {
		t.Fatalf("unreadable chain must be an error, got %v %v", m, err)
	}
}
