package sandbox

import (
	"sort"
	"strings"
)

// Set is an immutable set of string-like names (properties, features). The
// zero value is the empty set. Operations return new sets; a Set is safe to
// share between goroutines.
type Set[T ~string] struct {
	m map[T]struct{}
}

// NewSet returns a set holding items.
func NewSet[T ~string](items ...T) Set[T] {
	m := make(map[T]struct{}, len(items))
	for _, it := range items {
		m[it] = struct{}{}
	}
	return Set[T]{m: m}
}

// Has reports whether item is in the set.
func (s Set[T]) Has(item T) bool {
	_, ok := s.m[item]
	return ok
}

// Len is the number of items.
func (s Set[T]) Len() int { return len(s.m) }

// Union returns the items of s and every other set.
func (s Set[T]) Union(others ...Set[T]) Set[T] {
	out := NewSet(s.Items()...)
	for _, o := range others {
		for it := range o.m {
			out.m[it] = struct{}{}
		}
	}
	return out
}

// Missing returns the items of required that s lacks.
func (s Set[T]) Missing(required Set[T]) Set[T] {
	var miss []T
	for it := range required.m {
		if !s.Has(it) {
			miss = append(miss, it)
		}
	}
	return NewSet(miss...)
}

// Contains reports whether s holds every item of other.
func (s Set[T]) Contains(other Set[T]) bool { return s.Missing(other).Len() == 0 }

// Items returns the items sorted by name.
func (s Set[T]) Items() []T {
	out := make([]T, 0, len(s.m))
	for it := range s.m {
		out = append(out, it)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// String renders the set as "{a, b}" in sorted order.
func (s Set[T]) String() string {
	items := s.Items()
	parts := make([]string, len(items))
	for i, it := range items {
		parts[i] = string(it)
	}
	return "{" + strings.Join(parts, ", ") + "}"
}
