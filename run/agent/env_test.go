package agent

import "testing"

func TestRunnerEnv(t *testing.T) {
	for name, c := range map[string]struct {
		base        map[string]string
		temp, tools string
	}{
		"none":   {base: map[string]string{}, temp: "/tmp", tools: "/tmp/runbox-toolcache"},
		"tmpdir": {base: map[string]string{"TMPDIR": "/t"}, temp: "/t", tools: "/t/runbox-toolcache"},
		"box":    {base: map[string]string{"TMPDIR": "/t", "RUNNER_TEMP": "/r", "RUNNER_TOOL_CACHE": "/tc"}, temp: "/r", tools: "/tc"},
	} {
		t.Run(name, func(t *testing.T) {
			j := &jobRun{cfg: Config{BaseEnv: c.base}}
			env := j.processEnv(map[string]string{"RUNNER_OS": "step"})
			if env["RUNNER_TEMP"] != c.temp || env["RUNNER_TOOL_CACHE"] != c.tools || env["RUNNER_OS"] != "step" || env["RUNNER_ARCH"] == "" {
				t.Fatal(env)
			}
		})
	}
}

func TestWithToken(t *testing.T) {
	gh := map[string]any{"repository": "o/r"}
	in := map[string]any{"github": gh, "vars": 1}
	out := withToken(in, "t1")
	if out["github"].(map[string]any)["token"] != "t1" || gh["token"] != nil || out["vars"] != 1 {
		t.Fatal(out, gh)
	}
	set := map[string]any{"github": map[string]any{"token": "t0"}}
	if withToken(set, "t1")["github"].(map[string]any)["token"] != "t0" || withToken(in, "")["github"].(map[string]any)["token"] != nil {
		t.Fatal("kept")
	}
	if withToken(nil, "t1")["github"].(map[string]any)["token"] != "t1" {
		t.Fatal("nil contexts")
	}
}
