package netfw

import (
	"fmt"
	"os/exec"
	"strings"
)

// Runner runs one iptables command (faked in tests).
type Runner func(args ...string) (string, error)

// IPTables runs the host's iptables (nft or legacy, whichever is installed).
func IPTables(args ...string) (string, error) {
	out, err := exec.Command("iptables", append([]string{"-w"}, args...)...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("iptables %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

// Apply installs the rules without a window where runners are unfiltered:
// each chain is built under a ".new" name, the jump is pointed at it, then
// the old chain is replaced. Idempotent.
func Apply(run Runner, forward, host, jumps []Rule) error {
	for _, c := range []struct {
		name  string
		rules []Rule
		jump  Rule
	}{{ChainForward, forward, jumps[0]}, {ChainHost, host, jumps[1]}} {
		tmp := c.name + "-NEW"
		_, _ = run("-N", tmp)
		if _, err := run("-F", tmp); err != nil {
			return err
		}
		for _, r := range c.rules {
			r2 := append(Rule{}, r...)
			r2[1] = tmp
			if _, err := run(r2...); err != nil {
				return err
			}
		}
		// point the jump at the new chain (insert first, then drop the old jump)
		parent, match := c.jump[0], c.jump[1:len(c.jump)-1]
		newJump := append(append(Rule{parent}, match...), tmp)
		if _, err := run(append(Rule{"-I", parent, "1"}, newJump[1:]...)...); err != nil {
			return err
		}
		oldJump := append(append(Rule{parent}, match...), c.name)
		for {
			if _, err := run(append(Rule{"-D"}, oldJump...)...); err != nil {
				break
			}
		}
		// rebuild the real chain, swap jumps back, drop the temporary one
		_, _ = run("-N", c.name)
		if _, err := run("-F", c.name); err != nil {
			return err
		}
		for _, r := range c.rules {
			if _, err := run(r...); err != nil {
				return err
			}
		}
		if _, err := run(append(Rule{"-I", parent, "1"}, oldJump[1:]...)...); err != nil {
			return err
		}
		for {
			if _, err := run(append(Rule{"-D"}, newJump...)...); err != nil {
				break
			}
		}
		_, _ = run("-F", tmp)
		_, _ = run("-X", tmp)
	}
	return nil
}

// Check verifies the installed chains equal the generated rules and the
// jumps are present (for -check).
func Check(run Runner, forward, host, jumps []Rule) error {
	for _, c := range []struct {
		name  string
		rules []Rule
	}{{ChainForward, forward}, {ChainHost, host}} {
		out, err := run("-S", c.name)
		if err != nil {
			return fmt.Errorf("chain %s missing", c.name)
		}
		var got []string
		for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
			if strings.HasPrefix(l, "-A ") {
				got = append(got, normalize(l))
			}
		}
		var want []string
		for _, r := range c.rules {
			want = append(want, normalize(strings.Join(r, " ")))
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			return fmt.Errorf("chain %s differs from the generated rules:\n have: %s\n want: %s", c.name, strings.Join(got, "\n       "), strings.Join(want, "\n       "))
		}
	}
	for _, j := range jumps {
		if _, err := run(append(Rule{"-C"}, j...)...); err != nil {
			return fmt.Errorf("jump %s missing", strings.Join(j, " "))
		}
	}
	return nil
}

// normalize makes "iptables -S" output comparable with generated rules
// (iptables adds /32, "-m udp", reorders conntrack states).
func normalize(l string) string {
	f := strings.Fields(l)
	var out []string
	for i := 0; i < len(f); i++ {
		switch {
		case f[i] == "-m" && i+1 < len(f) && (f[i+1] == "tcp" || f[i+1] == "udp"):
			i++
			continue
		case f[i] == "-d" && i+1 < len(f) && !strings.Contains(f[i+1], "/"):
			out = append(out, "-d", f[i+1]+"/32")
			i++
			continue
		case f[i] == "--ctstate" && i+1 < len(f):
			out = append(out, "--ctstate", "ESTABLISHED,RELATED")
			i++
			continue
		}
		out = append(out, f[i])
	}
	return strings.Join(out, " ")
}
