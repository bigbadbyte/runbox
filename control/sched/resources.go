package sched

// Resources is what a job needs from a host or, as a capacity, what a
// worker can admit (RFC 009 slice 6). A zero field needs nothing or, in a
// capacity, sets no limit.
type Resources struct {
	CPUs     float64 `json:"cpus,omitempty"`
	MemoryMB int64   `json:"memoryMB,omitempty"`
	DiskMB   int64   `json:"diskMB,omitempty"`
}

// Offer is a worker asking for a job: its name, the labels it serves and
// the capacity it can admit (zero: any).
type Offer struct {
	Worker   string
	Labels   []string
	Capacity Resources
}

// Fits reports whether a job needing r fits capacity c.
func (r Resources) Fits(c Resources) bool {
	return fits(r.CPUs, c.CPUs) && fits(float64(r.MemoryMB), float64(c.MemoryMB)) && fits(float64(r.DiskMB), float64(c.DiskMB))
}

func fits(need, capacity float64) bool { return capacity <= 0 || need <= capacity }

// Max is the larger of r and o in each field.
func (r Resources) Max(o Resources) Resources {
	return Resources{CPUs: max(r.CPUs, o.CPUs), MemoryMB: max(r.MemoryMB, o.MemoryMB), DiskMB: max(r.DiskMB, o.DiskMB)}
}

// IsZero: nothing needed (or, as a capacity, no limit).
func (r Resources) IsZero() bool { return r == Resources{} }
