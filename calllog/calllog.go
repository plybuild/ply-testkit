// Package calllog records concurrent calls made to test fakes.
package calllog

import (
	"slices"
	"sync"
)

// Log stores calls in arrival order. Its zero value is ready to use.
// A Log must not be copied after first use.
type Log[T any] struct {
	mu    sync.Mutex
	calls []T
}

// Add records one call.
func (l *Log[T]) Add(call T) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.calls = append(l.calls, call)
}

// Calls returns a snapshot. Elements are copied by value.
func (l *Log[T]) Calls() []T {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}
