package sched

// Enqueue adds a job. It returns the jobs its concurrency group cancels
// (the caller stops those that are running).
func (q *Queue) Enqueue(it Item) ([]string, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if _, dup := q.items[it.ID]; dup {
		return nil, ErrDuplicate
	}
	q.seq++
	e := &entry{Item: it, seq: q.seq, state: Pending}
	q.items[it.ID] = e
	if it.Group == "" {
		return nil, nil
	}
	g := q.groups[it.Group]
	if g == nil {
		g = &group{}
		q.groups[it.Group] = g
	}
	if g.active == "" {
		g.active = it.ID
		return nil, nil
	}
	var cancelled []string
	if g.pending != "" {
		cancelled = append(cancelled, g.pending)
		q.items[g.pending].state = Cancelled
	}
	g.pending = it.ID
	if it.CancelInProgress {
		active := q.items[g.active]
		cancelled = append(cancelled, active.ID)
		q.finish(active, Cancelled)
	}
	return cancelled, nil
}

// Cancel stops a pending or leased job (its lease turns stale).
func (q *Queue) Cancel(id string) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	e, ok := q.items[id]
	if !ok {
		return ErrNotFound
	}
	if e.state == Done || e.state == Cancelled {
		return ErrFinished
	}
	q.finish(e, Cancelled)
	return nil
}

// finish ends a job and moves its group on: the pending job becomes
// active.
func (q *Queue) finish(e *entry, s State) {
	e.state, e.worker = s, ""
	g := q.groups[e.Group]
	if g == nil {
		return
	}
	switch e.ID {
	case g.active:
		g.active, g.pending = g.pending, ""
	case g.pending:
		g.pending = ""
	}
	if g.active == "" && g.pending == "" {
		delete(q.groups, e.Group)
	}
}
