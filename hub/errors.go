package hub

import (
	"errors"
	"fmt"
	"time"
)

// Sentinel errors; concrete errors wrap them (errors.Is).
var (
	// ErrInvalidJob: the job is malformed or outside its profile's bounds
	// (HTTP 422). *InvalidJobError lists every violation.
	ErrInvalidJob = errors.New("invalid sandbox job")
	// ErrUnknownClient: the caller is not a configured client.
	ErrUnknownClient = errors.New("unknown client")
	// ErrProfileDenied: the profile does not exist or the client may not use it.
	ErrProfileDenied = errors.New("profile not available to client")
	// ErrAdmission: the hub has no room now (HTTP 429). *Refusal says why
	// and when to retry. It is an answer, not a failure.
	ErrAdmission = errors.New("admission refused")
	// ErrExists: the client already has a sandbox with that name.
	ErrExists = errors.New("sandbox name in use")
	// ErrWrongMode: the call does not fit the sandbox's mode (Exec on an
	// agent-mode sandbox).
	ErrWrongMode = errors.New("wrong sandbox mode")
	// ErrRemoving: the sandbox is being removed right now; retry later.
	ErrRemoving = errors.New("sandbox removal in progress")
	// ErrInUse: a profile or client can't be removed while in use.
	ErrInUse = errors.New("in use")
	// ErrClosed: the hub was closed.
	ErrClosed = errors.New("hub closed")
)

// Refusal is admission's "not now": the reason and when to try again. It
// is returned as an error so the Create signature stays simple; test it
// with errors.As (or errors.Is ErrAdmission).
type Refusal struct {
	Reason     string
	RetryAfter time.Duration
	// Causes are short machine-readable reasons for metrics (an
	// admission's own vocabulary, e.g. "cpus", "memory"); may be empty.
	Causes []string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("%s: %s (retry after %s)", ErrAdmission, r.Reason, r.RetryAfter)
}

// Unwrap makes errors.Is(err, ErrAdmission) true.
func (r *Refusal) Unwrap() error { return ErrAdmission }
