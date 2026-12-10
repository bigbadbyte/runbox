package logs

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/bigbadbyte/runbox/run/agent"
	"github.com/bigbadbyte/runbox/run/exec"
)

// Dir keeps a run on disk: <dir>/<instance>.jsonl (the agent/v1 events, one
// per line, already masked by the agent) and <dir>/report.json. Files are
// 0600, the directory 0700. Write errors are kept; Err returns the first.
type Dir struct {
	mu    sync.Mutex
	dir   string
	files map[string]*os.File
	err   error
}

// NewDir creates dir if needed.
func NewDir(dir string) (*Dir, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	return &Dir{dir: dir, files: map[string]*os.File{}}, nil
}

// Err is the first write error, or nil.
func (d *Dir) Err() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.err
}

func (d *Dir) Event(inst string, e agent.Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f, ok := d.files[inst]
	if !ok {
		var err error
		f, err = os.OpenFile(filepath.Join(d.dir, FileName(inst)+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if d.keep(err) {
			return
		}
		d.files[inst] = f
	}
	b, _ := json.Marshal(e) // an Event always marshals
	_, err := f.Write(append(b, '\n'))
	d.keep(err)
}

// Report writes report.json and closes the event files.
func (d *Dir) Report(r *exec.Report) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for k, f := range d.files {
		d.keep(f.Close())
		delete(d.files, k)
	}
	b, _ := json.MarshalIndent(reportOf(r), "", "  ")
	d.keep(os.WriteFile(filepath.Join(d.dir, "report.json"), append(b, '\n'), 0o600))
}

func (d *Dir) keep(err error) bool {
	if err != nil && d.err == nil {
		d.err = err
	}
	return err != nil
}

// FileName makes an instance name ("build (1.24, linux)") safe as a file
// name: anything but letters, digits, '.', '-' and '_' becomes '_'.
func FileName(inst string) string {
	s := strings.Map(func(r rune) rune {
		if r == '.' || r == '-' || r == '_' || r >= '0' && r <= '9' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' {
			return r
		}
		return '_'
	}, inst)
	if strings.Trim(s, ".") == "" {
		return "_" + s
	}
	return s
}

// InstanceJSON, JobJSON and ReportJSON are the shape of report.json.
type (
	InstanceJSON struct {
		Name    string            `json:"name"`
		Result  string            `json:"result"`
		Outputs map[string]string `json:"outputs,omitempty"`
		Error   string            `json:"error,omitempty"`
	}
	JobJSON struct {
		ID        string            `json:"id"`
		Result    string            `json:"result"`
		Outputs   map[string]string `json:"outputs,omitempty"`
		Error     string            `json:"error,omitempty"`
		Instances []InstanceJSON    `json:"instances,omitempty"`
	}
	ReportJSON struct {
		Result string    `json:"result"`
		Jobs   []JobJSON `json:"jobs"`
	}
)

func reportOf(r *exec.Report) ReportJSON {
	out := ReportJSON{Result: string(r.Result), Jobs: []JobJSON{}}
	for _, j := range r.Jobs {
		jj := JobJSON{ID: j.ID, Result: string(j.Result), Outputs: j.Outputs, Error: errText(j.Err)}
		for _, in := range j.Instances {
			jj.Instances = append(jj.Instances, InstanceJSON{in.Name, string(in.Result), in.Outputs, errText(in.Err)})
		}
		out.Jobs = append(out.Jobs, jj)
	}
	return out
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
