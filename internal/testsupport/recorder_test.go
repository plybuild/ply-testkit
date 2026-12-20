package testsupport

import (
	"slices"
	"testing"
)

func TestRecorderKeepsReportsUntilFinish(t *testing.T) {
	r := &Recorder{T: t}
	var order []string
	r.Cleanup(func() {
		order = append(order, "first")
		r.Errorf("%s over limit", "request")
	})
	r.Cleanup(func() {
		order = append(order, "second")
		r.Logf("n=%d", 2)
		r.Cleanup(func() { order = append(order, "registered during cleanup") })
	})
	r.Logf("n=%d", 1)
	if len(order) != 0 {
		t.Fatalf("cleanups ran before Finish: %v", order)
	}
	logs, errors := r.Finish()
	if !slices.Equal(order, []string{"second", "registered during cleanup", "first"}) {
		t.Fatalf("cleanup order %v", order)
	}
	if !slices.Equal(logs, []string{"n=1", "n=2"}) || !slices.Equal(errors, []string{"request over limit"}) {
		t.Fatalf("logs %q, errors %q", logs, errors)
	}
	if t.Failed() {
		t.Fatal("a recorded error failed the test")
	}
	if again, _ := r.Finish(); !slices.Equal(again, logs) || len(order) != 3 {
		t.Fatalf("second Finish: logs %q, cleanups %v", again, order)
	}
}
