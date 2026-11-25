// Package inventory stores the small owner record a driver keeps next to
// each sandbox on disk, so a restarted caller can find (List) and take over
// (Adopt) the sandboxes it made, and never another owner's.
package inventory

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Record is what a driver writes for one sandbox.
type Record struct {
	ID      string            `json:"id"`
	Owner   string            `json:"owner"`
	Name    string            `json:"name"`
	Labels  map[string]string `json:"labels,omitempty"`
	Network string            `json:"network,omitempty"`
	// PID and Start identify the process that holds the sandbox (jail:
	// the creating process); zero = not tracked.
	PID   int    `json:"pid,omitempty"`
	Start uint64 `json:"start,omitempty"`
	// PIDNS is the PID namespace PID belongs to (/proc/self/ns/pid link).
	PIDNS string `json:"pidns,omitempty"`
}

// Write stores r at path (mode 0600).
func Write(path string, r Record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write owner record: %w", err)
	}
	return nil
}

// Read loads the record at path.
func Read(path string) (Record, error) {
	var r Record
	data, err := os.ReadFile(path)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return r, fmt.Errorf("owner record %s: %w", path, err)
	}
	if r.ID == "" || r.Owner == "" {
		return r, fmt.Errorf("owner record %s: id and owner required", path)
	}
	return r, nil
}

// Entries returns the names in dir that start with prefix. A missing dir
// is empty, not an error.
func Entries(dir, prefix string) ([]string, error) {
	des, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, de := range des {
		if strings.HasPrefix(de.Name(), prefix) {
			out = append(out, de.Name())
		}
	}
	return out, nil
}

// SafeID reports whether id is one plain path component.
func SafeID(id string) bool {
	return id != "" && id != "." && id != ".." && !strings.ContainsAny(id, "/\x00")
}

// procRoot is /proc; a variable for tests.
var procRoot = "/proc"

// Self returns this process's pid, start time and PID namespace.
func Self() (int, uint64, string) {
	pid := os.Getpid()
	start, _ := StartTime(pid)
	return pid, start, pidNS()
}

func pidNS() string {
	ns, _ := os.Readlink(filepath.Join(procRoot, "self", "ns", "pid"))
	return ns
}

// StartTime is field 22 of /proc/<pid>/stat (clock ticks since boot).
func StartTime(pid int) (uint64, error) {
	data, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return 0, err
	}
	// The command name (field 2) may hold spaces; fields resume after ")".
	i := strings.LastIndexByte(string(data), ')')
	if i < 0 {
		return 0, errors.New("malformed stat")
	}
	f := strings.Fields(string(data[i+1:]))
	if len(f) < 20 {
		return 0, errors.New("short stat")
	}
	return strconv.ParseUint(f[19], 10, 64)
}

// Claim returns r recorded as held by this process.
func (r Record) Claim() Record {
	r.PID, r.Start, r.PIDNS = Self()
	return r
}

// HeldByOther reports whether a live process other than this one wrote r
// (Alive, so unknown counts as held).
func (r Record) HeldByOther() bool {
	if pid, start, ns := Self(); r.PID == pid && r.Start == start && r.PIDNS == ns {
		return false
	}
	return r.Alive()
}

// Alive reports whether the process that wrote r still runs. It errs on
// the side of "alive" (nothing is reaped) when it can't tell: an untracked
// record, a writer in another PID namespace (its pid means nothing here),
// or a start time that can't be read for a live pid.
func (r Record) Alive() bool {
	if r.PID <= 0 || r.PIDNS == "" || r.PIDNS != pidNS() {
		return true
	}
	start, err := StartTime(r.PID)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil || r.Start == 0 {
		return true
	}
	return start == r.Start
}
