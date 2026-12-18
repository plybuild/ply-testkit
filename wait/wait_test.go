package wait

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// fatalRecorder records the first fatal failure and stops only the goroutine
// that reported it, so a test can inspect the failure and continue.
type fatalRecorder struct {
	*testing.T
	message string
	failed  bool
}

func (r *fatalRecorder) Fatal(args ...any) { r.stop(fmt.Sprint(args...)) }

func (r *fatalRecorder) Fatalf(format string, args ...any) { r.stop(fmt.Sprintf(format, args...)) }

func (r *fatalRecorder) stop(message string) {
	r.failed, r.message = true, message
	runtime.Goexit()
}

// fatal runs f in its own goroutine and returns the fatal failure it reported.
func fatal(t *testing.T, f func(testing.TB)) (string, bool) {
	r := &fatalRecorder{T: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		f(r)
	}()
	<-done
	return r.message, r.failed
}

func TestUntilObservesStateAndBoundsWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ready := make(chan struct{})
		go func() {
			time.Sleep(20 * time.Millisecond)
			close(ready)
		}()
		Until(t, "ready", time.Second, func() (bool, string) {
			select {
			case <-ready:
				return true, "ready"
			default:
				return false, "pending"
			}
		})
		select {
		case <-ready:
		default:
			t.Fatal("returned before ready")
		}
		start := time.Now()
		limit := 137 * time.Millisecond
		checks := 0
		message, failed := fatal(t, func(t testing.TB) {
			Until(t, "worker stopped", limit, func() (bool, string) {
				checks++
				return false, fmt.Sprintf("attempt %d", checks)
			})
		})
		if !failed || !strings.Contains(message, "worker stopped") || !strings.Contains(message, fmt.Sprintf("attempt %d", checks)) || time.Since(start) != limit {
			t.Fatalf("elapsed %s, failed %v: %q", time.Since(start), failed, message)
		}
	})
}

func TestUntilMarksMissingObservation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		message, failed := fatal(t, func(t testing.TB) {
			Until(t, "listener", 10*time.Millisecond, func() (bool, string) { return false, "" })
		})
		if !failed || !strings.Contains(message, "listener") || !strings.Contains(message, "no observation") {
			t.Fatalf("failed %v: %q", failed, message)
		}
	})
}

func TestUntilFailsInsideCleanup(t *testing.T) {
	if os.Getenv("TEST_WAIT_CHILD") == "cleanup" {
		t.Cleanup(func() {
			Until(t, "cleanup state", 0, func() (bool, string) { return false, "still pending" })
		})
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestUntilFailsInsideCleanup$", "-test.v")
	cmd.Env = append(os.Environ(), "TEST_WAIT_CHILD=cleanup")
	out, err := cmd.CombinedOutput()
	log := string(out)
	if err == nil || !strings.Contains(log, "--- FAIL: TestUntilFailsInsideCleanup") || !strings.Contains(log, "cleanup state") || !strings.Contains(log, "still pending") {
		t.Fatalf("cleanup timeout not reported as failure: %v\n%s", err, log)
	}
}

func TestFileReadsPublishedContents(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "ready")
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte("complete"), 0600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- os.Rename(tmp, path) }()
	b := File(t, path, 5*time.Second)
	if publishErr := <-done; publishErr != nil {
		t.Fatal(publishErr)
	}
	if string(b) != "complete" {
		t.Fatalf("read %q", b)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		limit := 70 * time.Millisecond
		message, failed := fatal(t, func(t testing.TB) { File(t, tmp, limit) })
		if !failed || !strings.Contains(message, tmp) || !strings.Contains(message, os.ErrNotExist.Error()) || time.Since(start) != limit {
			t.Fatalf("missing file after %s, failed %v: %q", time.Since(start), failed, message)
		}
		start = time.Now()
		message, failed = fatal(t, func(t testing.TB) { File(t, dir, time.Minute) })
		if !failed || !strings.Contains(message, dir) || time.Since(start) != 0 {
			t.Fatalf("read error after %s, failed %v: %q", time.Since(start), failed, message)
		}
	})
}
