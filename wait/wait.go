// Package wait polls for externally observable state. Use testing/synctest
// for logic driven by timers or goroutines within a single process.
package wait

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"testing"
	"time"
)

// Until checks ready immediately and polls until it reports true, at most
// for limit. On timeout it fails the test with what, limit and the last
// observation. Call it from the test goroutine or a cleanup function.
//
// The predicate must return promptly. The second result describes what the
// predicate saw, such as an HTTP status, an error or a count. Return it on
// every call, also when not ready.
func Until(t testing.TB, what string, limit time.Duration, ready func() (bool, string)) {
	t.Helper()
	if err := until(what, limit, ready); err != nil {
		t.Fatal(err)
	}
}

func until(what string, limit time.Duration, ready func() (bool, string)) error {
	deadline := time.Now().Add(limit)
	for {
		ok, observed := ready()
		if ok {
			return nil
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			if observed == "" {
				observed = "none; the predicate returned no observation"
			}
			return fmt.Errorf("timed out after %s waiting for %s (last observation: %s)", limit, what, observed)
		}
		time.Sleep(min(5*time.Millisecond, remaining))
	}
}

// File returns the contents published by an atomic rename to path. Only a
// missing file is retried. Other read errors fail the test at once. An
// empty published file is a valid result.
func File(t testing.TB, path string, limit time.Duration) []byte {
	t.Helper()
	var data []byte
	var readErr error
	Until(t, path, limit, func() (bool, string) {
		data, readErr = os.ReadFile(path)
		if errors.Is(readErr, fs.ErrNotExist) {
			return false, fs.ErrNotExist.Error()
		}
		return true, ""
	})
	if readErr != nil {
		t.Fatal(readErr)
	}
	return data
}
