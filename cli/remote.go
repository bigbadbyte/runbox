package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/bigbadbyte/runbox/control/api"
	"github.com/bigbadbyte/runbox/control/client"
	"github.com/bigbadbyte/runbox/control/store"
)

// Environment of the server commands (submit, runs, logs, cancel).
const (
	EnvServer = "RUNBOX_SERVER" // the API base URL
	EnvToken  = "RUNBOX_TOKEN"  // the API token
)

const defaultServer = "http://127.0.0.1:8740"

// remote is what the server commands share: how to reach the API. The
// token never comes from a flag value (other users could read it from the
// process list): RUNBOX_TOKEN or -token-file.
type remote struct {
	readFile func(string) ([]byte, error)
	getenv   func(string) string
}

type remoteFlags struct{ server, tokenFile string }

func (r remote) withDefaults() remote {
	if r.readFile == nil {
		r.readFile = os.ReadFile
	}
	if r.getenv == nil {
		r.getenv = os.Getenv
	}
	return r
}

func (r remote) flags(fs *flag.FlagSet) *remoteFlags {
	f := &remoteFlags{}
	fs.StringVar(&f.server, "server", "", "the API base URL (default $"+EnvServer+", else "+defaultServer+")")
	fs.StringVar(&f.tokenFile, "token-file", "", "a file holding the API token (default: $"+EnvToken+")")
	return f
}

func (r remote) client(f *remoteFlags) (*client.Client, error) {
	base := f.server
	if base == "" {
		base = r.getenv(EnvServer)
	}
	if base == "" {
		base = defaultServer
	}
	tok := r.getenv(EnvToken)
	if f.tokenFile != "" {
		b, err := r.readFile(f.tokenFile)
		if err != nil {
			return nil, err
		}
		tok = strings.TrimSpace(string(b))
	}
	if tok == "" {
		return nil, fmt.Errorf("no API token: set $%s or -token-file", EnvToken)
	}
	return &client.Client{Base: base, Token: tok}, nil
}

// printRun prints a run as one line per job under a header line.
func printRun(w io.Writer, r api.RunJSON) {
	fmt.Fprintf(w, "%s  %s  %s\n", r.ID, r.Workflow, r.State)
	for _, j := range r.Jobs {
		fmt.Fprintf(w, "  %-20s %-10s %d/%d\n", j.Name, j.State, j.Done, j.Steps)
	}
}

// exitOf is a finished run's exit code: 0 only if it succeeded.
func exitOf(state string) int {
	if state == string(store.Succeeded) {
		return ExitOK
	}
	return ExitFail
}

// eventData is the part of an event's data the log view shows.
type eventData struct {
	Text       string `json:"text"`
	Name       string `json:"name"`
	Step       int    `json:"step"`
	Conclusion string `json:"conclusion"`
	State      string `json:"state"`
	Error      string `json:"error"`
	Attempt    int    `json:"attempt"`
	JobAttempt int    `json:"jobAttempt"`
}

// eventLine renders an event for `runbox logs` ("" : not shown).
var eventLine = map[string]func(job string, d eventData) string{
	"log":        func(job string, d eventData) string { return job + " | " + d.Text },
	"step-start": func(job string, d eventData) string { return fmt.Sprintf("%s > %s", job, d.Name) },
	"step-end": func(job string, d eventData) string {
		out := fmt.Sprintf("%s < step %d: %s", job, d.Step, d.Conclusion)
		if d.Attempt > 1 {
			out += fmt.Sprintf(" (attempt %d)", d.Attempt)
		}
		return out
	},
	"state": func(job string, d eventData) string {
		out := "run " + d.State
		if job != "" {
			out = job + " " + d.State
		}
		if d.Error != "" {
			out += ": " + d.Error
		}
		return "== " + out
	},
}

// printEvent writes an event as text, or as its JSON line with asJSON.
func printEvent(w io.Writer, e api.EventJSON, asJSON bool) {
	if asJSON {
		b, _ := json.Marshal(e)
		fmt.Fprintf(w, "%s\n", b)
		return
	}
	render, ok := eventLine[e.Type]
	if !ok {
		return
	}
	var d eventData
	_ = json.Unmarshal(e.Data, &d)
	job := e.Job
	if d.JobAttempt > 1 {
		job = fmt.Sprintf("%s#%d", job, d.JobAttempt)
	}
	fmt.Fprintln(w, render(job, d))
}

// failWith prints a command's error and returns ExitFail.
func failWith(io IO, cmd string, err error) int {
	fmt.Fprintf(io.Stderr, "%s: %v\n", cmd, err)
	return ExitFail
}
