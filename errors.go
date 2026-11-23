package sandbox

import (
	"errors"
	"fmt"
	"strings"
)

// Sentinel errors. Concrete errors wrap these, so callers test with errors.Is.
var (
	// ErrIsolationUnavailable: no allowed backend meets the requirement.
	ErrIsolationUnavailable = errors.New("isolation_unavailable")
	// ErrUnsupported: the spec asks for something the backend does not honour.
	ErrUnsupported = errors.New("unsupported by backend")
	// ErrInvalidSpec: the spec or configuration is malformed.
	ErrInvalidSpec = errors.New("invalid sandbox spec")
	// ErrForeign: the sandbox belongs to another owner.
	ErrForeign = errors.New("sandbox belongs to another owner")
	// ErrNotFound: no such sandbox.
	ErrNotFound = errors.New("sandbox not found")
	// ErrRemoved: the sandbox was removed.
	ErrRemoved = errors.New("sandbox removed")
	// ErrStopped: the sandbox was stopped and accepts no more processes.
	ErrStopped = errors.New("sandbox stopped")
	// ErrDuplicate: a backend with that name is already registered.
	ErrDuplicate = errors.New("backend already registered")
)

// UnsupportedError lists every spec field a backend cannot honour.
type UnsupportedError struct {
	Backend string
	Fields  []string
}

func (e *UnsupportedError) Error() string {
	return fmt.Sprintf("backend %q does not support: %s", e.Backend, strings.Join(e.Fields, ", "))
}

// Unwrap makes errors.Is(err, ErrUnsupported) true.
func (e *UnsupportedError) Unwrap() error { return ErrUnsupported }

// Rejection explains why selection skipped one backend.
type Rejection struct {
	Backend string
	Missing PropertySet // required properties the backend lacks
	Reason  string      // why it is unavailable (not registered, preflight)
}

func (r Rejection) String() string {
	var why []string
	if r.Missing.Len() > 0 {
		why = append(why, "missing "+r.Missing.String())
	}
	if r.Reason != "" {
		why = append(why, r.Reason)
	}
	return r.Backend + ": " + strings.Join(why, "; ")
}

// UnavailableError is returned by Select when no allowed backend qualifies.
type UnavailableError struct {
	Required   PropertySet
	Rejections []Rejection
}

func (e *UnavailableError) Error() string {
	if len(e.Rejections) == 0 {
		return fmt.Sprintf("%s: no backend allowed (required %s)", ErrIsolationUnavailable, e.Required)
	}
	parts := make([]string, len(e.Rejections))
	for i, r := range e.Rejections {
		parts[i] = r.String()
	}
	return fmt.Sprintf("%s: required %s; %s", ErrIsolationUnavailable, e.Required, strings.Join(parts, "; "))
}

// Unwrap makes errors.Is(err, ErrIsolationUnavailable) true.
func (e *UnavailableError) Unwrap() error { return ErrIsolationUnavailable }
