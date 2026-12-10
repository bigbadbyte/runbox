package sched

import (
	"fmt"
	"testing"
)

func states(q *Queue, ids ...string) string {
	var out []string
	for _, id := range ids {
		s, _ := q.State(id)
		out = append(out, id+"="+string(s))
	}
	return fmt.Sprint(out)
}

// One active and one pending per group; a newer pending replaces the older.
func TestGroupQueueing(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "a", Group: "deploy"})
	enq(t, q, Item{ID: "b", Group: "deploy"})
	cancelled, err := q.Enqueue(Item{ID: "c", Group: "deploy"})
	if err != nil || fmt.Sprint(cancelled) != "[b]" {
		t.Fatal(cancelled, err)
	}
	enq(t, q, Item{ID: "free"})
	la, _ := q.Lease("w", nil)
	lf, _ := q.Lease("w", nil)
	if la.ID != "a" || lf.ID != "free" {
		t.Fatal(la, lf)
	}
	if _, ok := q.Lease("w", nil); ok {
		t.Fatal("c must wait for a")
	}
	mustOK(t, q.Complete(la))
	if id := leaseID(t, q); id != "c" {
		t.Fatal(id)
	}
	if got := states(q, "a", "b", "c"); got != "[a=done b=cancelled c=done]" {
		t.Fatal(got)
	}
	if len(q.groups) != 0 {
		t.Fatal(q.groups)
	}
}

func TestGroupCancelInProgress(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "a", Group: "g"})
	la, _ := q.Lease("w", nil)
	cancelled, err := q.Enqueue(Item{ID: "b", Group: "g", CancelInProgress: true})
	if err != nil || fmt.Sprint(cancelled) != "[a]" {
		t.Fatal(cancelled, err)
	}
	if err := q.Complete(la); err == nil {
		t.Fatal("cancelled lease completed")
	}
	if id := leaseID(t, q); id != "b" {
		t.Fatal(id)
	}
}

func TestGroupCancelPending(t *testing.T) {
	q, _ := newQ()
	enq(t, q, Item{ID: "a", Group: "g"})
	enq(t, q, Item{ID: "b", Group: "g"})
	mustOK(t, q.Cancel("b"))
	mustOK(t, q.Cancel("a"))
	if len(q.groups) != 0 {
		t.Fatal(q.groups)
	}
	enq(t, q, Item{ID: "c", Group: "g"})
	if id := leaseID(t, q); id != "c" {
		t.Fatal(id)
	}
}
