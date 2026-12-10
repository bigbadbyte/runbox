package agent

import (
	"context"
	"io"
)

// Proc is a process to start.
type Proc struct {
	Args   []string
	Env    []string // complete environment
	Dir    string
	Stdout io.Writer
	Stderr io.Writer
}

// Process is a started process.
type Process interface {
	// Wait returns the exit code once the process ended and its output is
	// flushed. A process killed because ctx ended returns ctx's error.
	Wait() (int, error)
}

// Host is everything the agent needs from its machine (the box): starting
// processes and a few files. cmd/runbox-agent implements it with os and
// os/exec; tests use a fake.
type Host interface {
	Start(ctx context.Context, p Proc) (Process, error)
	// TempFile creates an empty file named after pattern (os.CreateTemp)
	// and returns its path.
	TempFile(pattern string) (string, error)
	ReadFile(path string) ([]byte, error)
	WriteFile(path string, data []byte) error
	Remove(path string) error
	// MkdirAll creates a directory and its parents (the workspace).
	MkdirAll(path string) error
}
