package agent

import (
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"time"
)

// Protocol is the version of the agent's event stream.
const Protocol = "agent/v1"

// Event types of agent/v1.
const (
	EvHello     = "hello"      // first event: Protocol
	EvStepStart = "step-start" // Step, Name
	EvLog       = "log"        // Step, Stream ("stdout"/"stderr"), Text (one masked line)
	EvStepEnd   = "step-end"   // Step, Outcome, Conclusion, ExitCode
	EvOutput    = "output"     // Step, Key, Value (masked): a step output
	EvAnnot     = "annotation" // Step, Level, Text, File, Line
	EvSummary   = "summary"    // Step, Text: the step's GITHUB_STEP_SUMMARY
	EvJobEnd    = "job-end"    // Conclusion, ExitCode, Outputs
	// EvRequest asks the runner to move files (Request); the agent waits
	// for the Reply on its stdin (Remote). Runners without stores answer
	// with an error.
	EvRequest = "request"
)

// Event is one message of agent/v1, a JSON object per line.
type Event struct {
	Type       string            `json:"type"`
	Time       time.Time         `json:"time"`
	Protocol   string            `json:"protocol,omitempty"`
	Step       int               `json:"step,omitempty"` // 1-based step index
	Name       string            `json:"name,omitempty"`
	Stream     string            `json:"stream,omitempty"`
	Text       string            `json:"text,omitempty"`
	Key        string            `json:"key,omitempty"`
	Value      string            `json:"value,omitempty"`
	Outcome    string            `json:"outcome,omitempty"`
	Conclusion string            `json:"conclusion,omitempty"`
	ExitCode   int               `json:"exitCode,omitempty"`
	Level      string            `json:"level,omitempty"`
	File       string            `json:"file,omitempty"`
	Line       int               `json:"line,omitempty"`
	Outputs    map[string]string `json:"outputs,omitempty"`
	Attempt    int               `json:"attempt,omitempty"`    // a retried step's attempt (2, 3, …)
	JobAttempt int               `json:"jobAttempt,omitempty"` // a retried job's attempt, set by the runner
	Phase      string            `json:"phase,omitempty"`      // an action's pre or post hook on Step ("": the step)
	Request    *TransferRequest  `json:"request,omitempty"`
}

// MarkAttempt stamps e with a retried job's attempt (the first attempt's
// events stay unmarked).
func MarkAttempt(e Event, attempt int) Event {
	if attempt > 1 {
		e.JobAttempt = attempt
	}
	return e
}

// Sink receives the agent's events (the Transport port of RFC 004: a
// pipe, a socket, or RFC 005's network link).
type Sink interface {
	Send(Event) error
}

// SinkFunc adapts a function to Sink.
type SinkFunc func(Event) error

// Send implements Sink.
func (f SinkFunc) Send(e Event) error { return f(e) }

// JSONSink writes events as JSON lines. Safe for concurrent use.
type JSONSink struct {
	mu  sync.Mutex
	enc *json.Encoder
}

// NewJSONSink writes to w.
func NewJSONSink(w io.Writer) *JSONSink { return &JSONSink{enc: json.NewEncoder(w)} }

// Send implements Sink.
func (s *JSONSink) Send(e Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.enc.Encode(e); err != nil {
		return fmt.Errorf("agent: send %s: %w", e.Type, err)
	}
	return nil
}

// Decode reads an agent/v1 stream, calling f per event, until EOF. The
// first event must be a hello with this protocol.
func Decode(r io.Reader, f func(Event) error) error {
	dec := json.NewDecoder(r)
	for first := true; ; first = false {
		var e Event
		if err := dec.Decode(&e); err == io.EOF {
			return nil
		} else if err != nil {
			return fmt.Errorf("agent: decode: %w", err)
		}
		if first && (e.Type != EvHello || e.Protocol != Protocol) {
			return fmt.Errorf("agent: stream starts with %s %q, want %s %s", e.Type, e.Protocol, EvHello, Protocol)
		}
		if err := f(e); err != nil {
			return err
		}
	}
}
