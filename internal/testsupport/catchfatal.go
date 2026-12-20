package testsupport

import (
	"fmt"
	"runtime"
	"sync/atomic"
	"testing"
)

// CatchFatal runs f in its own goroutine and returns the first fatal failure f
// reported with Fatal or Fatalf, without failing t: the failure stops only
// that goroutine. Everything else f does with its testing.TB reaches t, so
// a cleanup f registers runs when t ends. A fatal failure reported after f
// has ended, such as one from that cleanup, fails t.
func CatchFatal(t testing.TB, f func(testing.TB)) (message string, failed bool) {
	t.Helper()
	r := &fatalRecorder{TB: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
	r.ended.Store(true)
	return r.message, r.failed
}

type fatalRecorder struct {
	testing.TB
	message string
	failed  bool
	ended   atomic.Bool
}

func (r *fatalRecorder) Fatal(args ...any) {
	r.TB.Helper()
	r.stop(fmt.Sprint(args...))
}

func (r *fatalRecorder) Fatalf(format string, args ...any) {
	r.TB.Helper()
	r.stop(fmt.Sprintf(format, args...))
}

func (r *fatalRecorder) stop(message string) {
	r.TB.Helper()
	if r.ended.Load() {
		r.TB.Fatal(message)
	}
	if !r.failed {
		r.message, r.failed = message, true
	}
	runtime.Goexit()
}
