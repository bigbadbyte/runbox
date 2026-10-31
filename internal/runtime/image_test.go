package runtime

import (
	"bufio"
	"os"
	"path"
	"regexp"
	"strings"
	"testing"
)

// The actions runner refuses hook scripts whose path doesn't end in .sh, .ps1
// or .js and fails every job with "... is not a valid path to a script".
// Guard the runner image against that (it shipped once without the suffix).
func TestRunnerImageHooksAreValidScriptPaths(t *testing.T) {
	f, err := os.Open("../../image/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	envRE := regexp.MustCompile(`^ENV\s+(ACTIONS_RUNNER_HOOK_[A-Z_]+)[=\s]+(\S+)`)
	copyRE := regexp.MustCompile(`^COPY\s+(?:--\S+\s+)*\S+\s+(\S+)`)
	copied := map[string]bool{}
	hooks := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if m := copyRE.FindStringSubmatch(line); m != nil {
			copied[m[1]] = true
		}
		if m := envRE.FindStringSubmatch(line); m != nil {
			hooks[m[1]] = m[2]
		}
	}
	if len(hooks) == 0 {
		t.Fatal("no ACTIONS_RUNNER_HOOK_* in image/Dockerfile; update this test if hooks were removed on purpose")
	}
	for k, p := range hooks {
		switch path.Ext(p) {
		case ".sh", ".ps1", ".js":
		default:
			t.Errorf("%s=%s: the runner only runs hooks ending in .sh, .ps1 or .js", k, p)
		}
		if !copied[p] {
			t.Errorf("%s=%s: no COPY to that path in image/Dockerfile", k, p)
		}
	}
}
