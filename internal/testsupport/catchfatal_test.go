package testsupport

import (
	"slices"
	"testing"
)

func TestCatchFatalRecordsFailureAndStopsOnlyItsGoroutine(t *testing.T) {
	for name, fail := range map[string]func(testing.TB){
		"Fatal":  func(t testing.TB) { t.Fatal("limit ", 3) },
		"Fatalf": func(t testing.TB) { t.Fatalf("limit %d", 3) },
	} {
		t.Run(name, func(t *testing.T) {
			var steps []string
			message, failed := CatchFatal(t, func(t testing.TB) {
				defer func() { steps = append(steps, "deferred") }()
				steps = append(steps, "before")
				fail(t)
				steps = append(steps, "after")
			})
			if !failed || message != "limit 3" || !slices.Equal(steps, []string{"before", "deferred"}) {
				t.Fatalf("failed %v: %q, steps %v", failed, message, steps)
			}
		})
	}
}

func TestCatchFatalKeepsFirstFailure(t *testing.T) {
	message, failed := CatchFatal(t, func(t testing.TB) {
		defer t.Fatal("second")
		t.Fatal("first")
	})
	if !failed || message != "first" {
		t.Fatalf("failed %v: %q", failed, message)
	}
}

func TestCatchFatalReportsNoFailure(t *testing.T) {
	ran := false
	message, failed := CatchFatal(t, func(testing.TB) { ran = true })
	if failed || message != "" || !ran {
		t.Fatalf("failed %v: %q, ran %v", failed, message, ran)
	}
}

func TestCatchFatalPassesOtherReportsToTheTest(t *testing.T) {
	r := &Recorder{T: t}
	cleaned := false
	message, failed := CatchFatal(r, func(t testing.TB) {
		t.Cleanup(func() { cleaned = true })
		t.Errorf("error %d", 1)
		t.Logf("log %d", 2)
	})
	if failed || message != "" {
		t.Fatalf("failed %v: %q", failed, message)
	}
	if cleaned {
		t.Fatal("cleanup ran before the test ended")
	}
	logs, errors := r.Finish()
	if !cleaned || !slices.Equal(logs, []string{"log 2"}) || !slices.Equal(errors, []string{"error 1"}) {
		t.Fatalf("cleaned %v, logs %q, errors %q", cleaned, logs, errors)
	}
}

func TestFatalAfterCatchEndedFailsTheTest(t *testing.T) {
	message, failed := CatchFatal(t, func(outer testing.TB) {
		var ended testing.TB
		CatchFatal(outer, func(t testing.TB) { ended = t })
		ended.Fatalf("late %s", "failure")
	})
	if !failed || message != "late failure" {
		t.Fatalf("failed %v: %q", failed, message)
	}
}
