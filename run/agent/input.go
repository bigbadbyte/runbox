package agent

import (
	"encoding/json"
	"fmt"
	"io"

	"github.com/bigbadbyte/runbox/spec"
)

// Input is what the executor hands the agent on stdin (agent/v1): the
// workflow's source (the agent parses it again, so both sides agree on the
// same file), the job, its contexts and its secrets. Secrets travel only
// on this pipe, never through files or the command line.
type Input struct {
	Protocol string            `json:"protocol"`
	File     string            `json:"file"` // the workflow's name, for messages
	Source   string            `json:"source"`
	Job      string            `json:"job"`
	Contexts map[string]any    `json:"contexts,omitempty"`
	Secrets  map[string]string `json:"secrets,omitempty"`
	Workdir  string            `json:"workdir"`
	NoNative bool              `json:"noNative,omitempty"` // Config.NoNative
	// Stores the runner has (StoreCaches, StoreArtifacts); any: it answers
	// request events with a Reply on stdin after this Input (Remote).
	Stores []string `json:"stores,omitempty"`
}

// ReadInput decodes an Input and resolves it to a Request.
func ReadInput(r io.Reader) (Input, Request, error) { return DecodeInput(json.NewDecoder(r)) }

// DecodeInput is ReadInput from dec (keep dec for the Replies: it may
// have read ahead).
func DecodeInput(dec *json.Decoder) (Input, Request, error) {
	var in Input
	if err := dec.Decode(&in); err != nil {
		return in, Request{}, fmt.Errorf("agent: input: %w", err)
	}
	if in.Protocol != Protocol {
		return in, Request{}, fmt.Errorf("agent: input protocol %q, want %s", in.Protocol, Protocol)
	}
	w, ds := spec.Parse(in.File, []byte(in.Source))
	if ds.HasErrors() {
		return in, Request{}, fmt.Errorf("agent: %s", ds)
	}
	j := w.Job(in.Job)
	if j == nil {
		return in, Request{}, fmt.Errorf("agent: no job %q in %s", in.Job, in.File)
	}
	return in, Request{Workflow: w, Job: j, Contexts: in.Contexts}, nil
}

// JobSecrets is the secrets a job may see: all of them, unless it
// declares secrets: (runbox), then only those.
func JobSecrets(j *spec.Job, all map[string]string) map[string]string {
	if j.Ext.Secrets == nil {
		return all
	}
	out := map[string]string{}
	for _, s := range j.Ext.Secrets {
		if v, ok := all[s.Value]; ok {
			out[s.Value] = v
		}
	}
	return out
}

// Exit codes of cmd/runbox-agent.
const (
	ExitSuccess   = 0
	ExitFailure   = 1 // a step failed
	ExitCancelled = 2
	ExitBadInput  = 3 // the input could not be read; no events but hello may follow
	ExitNothing   = 4 // `runbox-agent pack`: none of the paths exists
)

// ExitCode maps a conclusion to the agent's exit code.
func ExitCode(conclusion string) int {
	switch conclusion {
	case Success:
		return ExitSuccess
	case Cancelled:
		return ExitCancelled
	}
	return ExitFailure
}
