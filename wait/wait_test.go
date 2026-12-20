package wait

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/plybuild/ply-testkit/internal/testsupport"
)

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
		message, failed := testsupport.CatchFatal(t, func(t testing.TB) {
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
		message, failed := testsupport.CatchFatal(t, func(t testing.TB) {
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
	child := testsupport.RunTests(t, append(os.Environ(), "TEST_WAIT_CHILD=cleanup"), t.Name())
	child.Require(t, 1, testsupport.Fail)
	if !strings.Contains(child.Output, "cleanup state") || !strings.Contains(child.Output, "still pending") {
		t.Fatalf("cleanup timeout not reported:\n%s", child.Output)
	}
}

func TestUntilReportsFailureAtCallersLine(t *testing.T) {
	if os.Getenv("TEST_WAIT_CHILD") == "caller" {
		Until(t, "caller state", 0, func() (bool, string) { return false, "still pending" })
		return
	}
	child := testsupport.RunTests(t, append(os.Environ(), "TEST_WAIT_CHILD=caller"), t.Name())
	child.Require(t, 1, testsupport.Fail)
	if !strings.Contains(child.Output, " wait_test.go:") || strings.Contains(child.Output, " wait.go:") {
		t.Fatalf("failure not reported at the caller's line:\n%s", child.Output)
	}
}

func TestFileReturnsEmptyPublishedFileAtOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ready")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		if b := File(t, path, time.Minute); len(b) != 0 || time.Since(start) != 0 {
			t.Fatalf("read %q after %s", b, time.Since(start))
		}
	})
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
		message, failed := testsupport.CatchFatal(t, func(t testing.TB) { File(t, tmp, limit) })
		if !failed || !strings.Contains(message, tmp) || !strings.Contains(message, os.ErrNotExist.Error()) || time.Since(start) != limit {
			t.Fatalf("missing file after %s, failed %v: %q", time.Since(start), failed, message)
		}
		start = time.Now()
		message, failed = testsupport.CatchFatal(t, func(t testing.TB) { File(t, dir, time.Minute) })
		if !failed || !strings.Contains(message, dir) || time.Since(start) != 0 {
			t.Fatalf("read error after %s, failed %v: %q", time.Since(start), failed, message)
		}
	})
}
