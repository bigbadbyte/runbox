package scaler

import "sync"

// Budget is a process-wide cap on runner containers shared by all profiles
// (the root maxRunners). A nil *Budget means "no global cap".
//
// Scalers call TryAcquire before starting a runner and Release when it is gone.
// It is advisory per process: it counts runners this process started or adopted.
type Budget struct {
	mu    sync.Mutex
	limit int
	used  int
}

// NewBudget returns a Budget, or nil when limit <= 0 (unlimited).
func NewBudget(limit int) *Budget {
	if limit <= 0 {
		return nil
	}
	return &Budget{limit: limit}
}

// TryAcquire takes one slot; false when the cap is reached.
func (b *Budget) TryAcquire() bool {
	if b == nil {
		return true
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.limit {
		return false
	}
	b.used++
	return true
}

// Force takes a slot even above the cap (adopted leftovers already exist).
func (b *Budget) Force() {
	if b == nil {
		return
	}
	b.mu.Lock()
	b.used++
	b.mu.Unlock()
}

// Release returns one slot.
func (b *Budget) Release() {
	if b == nil {
		return
	}
	b.mu.Lock()
	if b.used > 0 {
		b.used--
	}
	b.mu.Unlock()
}

// Used returns the number of slots taken.
func (b *Budget) Used() int {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}
