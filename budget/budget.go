// Package budget measures wall-clock timing tests with real processes or
// network requests. Use testing/synctest for in-process logic tests.
package budget

import (
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

// Budget judges the durations of one class of requests against one limit.
// It is safe for concurrent use.
type Budget struct {
	limit time.Duration

	mu        sync.Mutex
	scenarios map[string]*record
}

type record struct {
	n       int
	longest time.Duration
}

// New returns a Budget for t. At cleanup it logs one line per scenario with
// the number of measurements, the longest duration and the limit, and fails
// the test for each scenario whose longest duration exceeded limit. Under
// the race detector it logs the same lines and judges nothing.
func New(t testing.TB, limit time.Duration) *Budget {
	b := &Budget{limit: limit, scenarios: map[string]*record{}}
	t.Cleanup(func() { b.report(t) })
	return b
}

// Measure runs request synchronously and records its duration under
// scenario, also when request stops the goroutine with t.Fatal. Include the
// entire response in request.
func (b *Budget) Measure(scenario string, request func()) {
	start := time.Now()
	defer func() { b.Observe(scenario, time.Since(start)) }()
	request()
}

// Observe records a duration the caller measured itself, such as the time
// to the first response header.
func (b *Budget) Observe(scenario string, took time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.scenarios[scenario]
	if s == nil {
		s = &record{}
		b.scenarios[scenario] = s
	}
	s.n++
	s.longest = max(s.longest, took)
}

func (b *Budget) report(t testing.TB) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, name := range slices.Sorted(maps.Keys(b.scenarios)) {
		s := b.scenarios[name]
		if raceEnabled {
			t.Logf("%s: n=%d max=%s budget %s (not judged under the race detector)", name, s.n, s.longest, b.limit)
			continue
		}
		t.Logf("%s: n=%d max=%s budget %s", name, s.n, s.longest, b.limit)
		if s.longest > b.limit {
			t.Errorf("%s exceeded its budget by %s", name, s.longest-b.limit)
		}
	}
}
