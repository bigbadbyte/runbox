// Package logfile keeps run logs in files (RFC 009 slice 7): the
// store.Logs default for servers whose state store should hold only state.
// Each run has a directory of chunks, <dir>/<run>/<first seq>.jsonl, of
// Chunk events each, one JSON event per line; reading a page opens only the
// chunks it covers. A line cut short by a crash is dropped when the run is
// next opened.
package logfile

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/bigbadbyte/runbox/control/store"
)

// DefaultChunk is the events per chunk file when Files.Chunk is 0.
const DefaultChunk = 1000

// Files is a store.Logs in a directory. Use one Files per directory.
type Files struct {
	Dir   string
	Chunk int // events per file (0: DefaultChunk)

	mu   sync.Mutex
	last map[string]int64 // run → last seq, once known
}

// line is an event as stored.
type line struct {
	Seq  int64     `json:"seq"`
	At   time.Time `json:"at"`
	Job  string    `json:"job,omitempty"`
	Type string    `json:"type"`
	Data []byte    `json:"data,omitempty"`
}

var runName = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9._-]{0,127}$`)

// ErrRunName: the run ID can't name a directory.
var ErrRunName = errors.New("logfile: bad run id")

func (f *Files) chunk() int64 {
	if f.Chunk > 0 {
		return int64(f.Chunk)
	}
	return DefaultChunk
}

func (f *Files) runDir(run string) (string, error) {
	if !runName.MatchString(run) {
		return "", fmt.Errorf("%w %q", ErrRunName, run)
	}
	return filepath.Join(f.Dir, run), nil
}

func (f *Files) chunkPath(dir string, first int64) string {
	return filepath.Join(dir, fmt.Sprintf("%012d.jsonl", first))
}

// firstOf is the first seq of the chunk holding seq.
func (f *Files) firstOf(seq int64) int64 { return (seq-1)/f.chunk()*f.chunk() + 1 }

// AppendEvents appends evs to run's log and returns the last seq.
func (f *Files) AppendEvents(_ context.Context, run string, evs ...store.Event) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, err := f.runDir(run)
	if err != nil {
		return 0, err
	}
	last, err := f.lastSeq(run, dir)
	if err != nil {
		return 0, err
	}
	for len(evs) > 0 {
		room := f.firstOf(last+1) + f.chunk() - 1 - last
		n := min(int64(len(evs)), room)
		if err := f.write(dir, last, evs[:n]); err != nil {
			return 0, err
		}
		last += n
		f.last[run] = last
		evs = evs[n:]
	}
	return last, nil
}

// write appends evs, numbered from after+1, to after+1's chunk.
func (f *Files) write(dir string, after int64, evs []store.Event) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	var b strings.Builder
	for i, e := range evs {
		data, _ := json.Marshal(line{Seq: after + 1 + int64(i), At: e.At, Job: e.Job, Type: e.Type, Data: e.Data})
		b.Write(data)
		b.WriteByte('\n')
	}
	fh, err := os.OpenFile(f.chunkPath(dir, f.firstOf(after+1)), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	_, err = fh.WriteString(b.String())
	return errors.Join(err, fh.Close())
}

// lastSeq is run's last seq: cached, else read from its newest chunk
// (whose cut-short last line, if any, is dropped).
func (f *Files) lastSeq(run, dir string) (int64, error) {
	if f.last == nil {
		f.last = map[string]int64{}
	}
	if n, ok := f.last[run]; ok {
		return n, nil
	}
	firsts, err := chunks(dir)
	if err != nil || len(firsts) == 0 {
		return 0, err
	}
	first := firsts[len(firsts)-1]
	n, err := repair(f.chunkPath(dir, first))
	if err != nil {
		return 0, err
	}
	f.last[run] = first - 1 + n
	return f.last[run], nil
}

// chunks lists the first seqs of dir's chunks, in order (none: no log).
func chunks(dir string) ([]int64, error) {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, e := range ents {
		if n, err := strconv.ParseInt(strings.TrimSuffix(e.Name(), ".jsonl"), 10, 64); err == nil && n > 0 {
			out = append(out, n)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out, nil
}

// repair cuts a chunk after its last whole line and counts its lines.
func repair(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	keep := strings.LastIndexByte(string(data), '\n') + 1
	if keep < len(data) {
		if err := os.Truncate(path, int64(keep)); err != nil {
			return 0, err
		}
	}
	return int64(strings.Count(string(data[:keep]), "\n")), nil
}

// Events returns up to limit events of run with seq > after (limit <= 0:
// all); a run without a log has none.
func (f *Files) Events(_ context.Context, run string, after int64, limit int) ([]store.Event, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	dir, err := f.runDir(run)
	if err != nil {
		return nil, err
	}
	last, err := f.lastSeq(run, dir)
	if err != nil {
		return nil, err
	}
	after = max(after, 0)
	var out []store.Event
	for first := f.firstOf(after + 1); first <= last && (limit <= 0 || len(out) < limit); first += f.chunk() {
		evs, err := readChunk(f.chunkPath(dir, first), after, last)
		if err != nil {
			return nil, err
		}
		out = append(out, evs...)
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// readChunk reads the events with after < seq <= last.
func readChunk(path string, after, last int64) ([]store.Event, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	sc := bufio.NewScanner(fh)
	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)
	var out []store.Event
	for sc.Scan() {
		var l line
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			return nil, fmt.Errorf("logfile: %s: %w", path, err)
		}
		if l.Seq > after && l.Seq <= last {
			out = append(out, store.Event{Seq: l.Seq, At: l.At, Job: l.Job, Type: l.Type, Data: l.Data})
		}
	}
	return out, sc.Err()
}
