package testsupport

import (
	"fmt"
	"slices"
	"sync"
	"testing"
)

// Recorder is a testing.TB that keeps what a helper logs with Logf, the
// errors it reports with Errorf and the cleanups it registers, instead of
// passing them to T. The test calls Finish to run the cleanups and read the
// lines. Every other method reaches T.
type Recorder struct {
	*testing.T

	mu       sync.Mutex
	logs     []string
	errors   []string
	cleanups []func()
}

func (r *Recorder) Logf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

func (r *Recorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func (r *Recorder) Cleanup(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cleanups = append(r.cleanups, f)
}

// Finish runs the registered cleanups, last registered first, and returns
// the recorded log lines and errors in the order they were reported.
func (r *Recorder) Finish() (logs, errors []string) {
	for {
		r.mu.Lock()
		n := len(r.cleanups)
		if n == 0 {
			defer r.mu.Unlock()
			return slices.Clone(r.logs), slices.Clone(r.errors)
		}
		cleanup := r.cleanups[n-1]
		r.cleanups = r.cleanups[:n-1]
		r.mu.Unlock()
		cleanup()
	}
}
