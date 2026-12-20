package budget

import (
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/plybuild/ply-testkit/internal/testsupport"
)

const childEnv = "TEST_BUDGET_CHILD"

func judgedOnly(t *testing.T) {
	t.Helper()
	if raceEnabled {
		t.Skip("budgets are not judged under the race detector; TestBudgetUnderRaceRunsAndDoesNotJudge covers this build")
	}
}

func TestBudgetFailsScenarioOverLimit(t *testing.T) {
	judgedOnly(t)
	synctest.Test(t, func(t *testing.T) {
		r := &testsupport.Recorder{T: t}
		New(r, time.Second).Measure("fetch manifest", func() { time.Sleep(1200 * time.Millisecond) })
		logs, errors := r.Finish()
		if !slices.Equal(logs, []string{"fetch manifest: n=1 max=1.2s budget 1s"}) || !slices.Equal(errors, []string{"fetch manifest exceeded its budget by 200ms"}) {
			t.Fatalf("logs %q, errors %q", logs, errors)
		}
	})
}

func TestBudgetKeepsMaximumPerScenario(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := &testsupport.Recorder{T: t}
		b := New(r, time.Second)
		var requests sync.WaitGroup
		for i := range 4 {
			requests.Go(func() {
				b.Measure("list", func() { time.Sleep(time.Duration(i+1) * 100 * time.Millisecond) })
			})
			requests.Go(func() {
				b.Measure("detail", func() { time.Sleep(time.Second + time.Duration(i+1)*100*time.Millisecond) })
			})
		}
		requests.Wait()
		logs, errors := r.Finish()
		wantLogs := []string{"detail: n=4 max=1.4s budget 1s", "list: n=4 max=400ms budget 1s"}
		wantErrors := []string{"detail exceeded its budget by 400ms"}
		if raceEnabled {
			for i := range wantLogs {
				wantLogs[i] += " (not judged under the race detector)"
			}
			wantErrors = nil
		}
		if !slices.Equal(logs, wantLogs) || !slices.Equal(errors, wantErrors) {
			t.Fatalf("logs %q, errors %q", logs, errors)
		}
	})
}

func TestBudgetRecordsRequestThatFails(t *testing.T) {
	judgedOnly(t)
	synctest.Test(t, func(t *testing.T) {
		r := &testsupport.Recorder{T: t}
		b := New(r, time.Second)
		message, failed := testsupport.CatchFatal(t, func(t testing.TB) {
			b.Measure("fetch manifest", func() {
				time.Sleep(600 * time.Millisecond)
				t.Fatal("request failed")
			})
		})
		logs, errors := r.Finish()
		if !failed || message != "request failed" || !slices.Equal(logs, []string{"fetch manifest: n=1 max=600ms budget 1s"}) || len(errors) != 0 {
			t.Fatalf("failed %v: %q, logs %q, errors %q", failed, message, logs, errors)
		}
	})
}

func TestBudgetObserveCountsCallerDuration(t *testing.T) {
	judgedOnly(t)
	r := &testsupport.Recorder{T: t}
	b := New(r, time.Second)
	b.Observe("list headers", 300*time.Millisecond)
	b.Observe("list headers", 1500*time.Millisecond)
	b.Observe("list headers", 300*time.Millisecond)
	logs, errors := r.Finish()
	if !slices.Equal(logs, []string{"list headers: n=3 max=1.5s budget 1s"}) || !slices.Equal(errors, []string{"list headers exceeded its budget by 500ms"}) {
		t.Fatalf("logs %q, errors %q", logs, errors)
	}
}

func TestBudgetAcceptsScenarioAtLimit(t *testing.T) {
	judgedOnly(t)
	r := &testsupport.Recorder{T: t}
	New(r, time.Second).Observe("fetch manifest", time.Second)
	logs, errors := r.Finish()
	if !slices.Equal(logs, []string{"fetch manifest: n=1 max=1s budget 1s"}) || len(errors) != 0 {
		t.Fatalf("logs %q, errors %q", logs, errors)
	}
}

func TestBudgetUnderRaceRunsAndDoesNotJudge(t *testing.T) {
	if !raceEnabled {
		t.Skip("covers the race detector build")
	}
	synctest.Test(t, func(t *testing.T) {
		r := &testsupport.Recorder{T: t}
		ran := false
		New(r, time.Second).Measure("fetch manifest", func() {
			ran = true
			time.Sleep(1200 * time.Millisecond)
		})
		logs, errors := r.Finish()
		if !ran || !slices.Equal(logs, []string{"fetch manifest: n=1 max=1.2s budget 1s (not judged under the race detector)"}) || len(errors) != 0 {
			t.Fatalf("ran %v, logs %q, errors %q", ran, logs, errors)
		}
	})
}

// The other tests read the report from a recorder. This one runs a real test
// in a child process to see the report decide the result of the run.
func TestBudgetDecidesResultOfTestRun(t *testing.T) {
	if os.Getenv(childEnv) == "1" {
		New(t, time.Second).Observe("fetch manifest", 1200*time.Millisecond)
		return
	}
	child := testsupport.RunTests(t, append(os.Environ(), childEnv+"=1"), t.Name())
	want := []string{"fetch manifest: n=1 max=1.2s budget 1s\n", "fetch manifest exceeded its budget by 200ms\n"}
	if raceEnabled {
		child.Require(t, 0, testsupport.Pass)
		want = []string{"fetch manifest: n=1 max=1.2s budget 1s (not judged under the race detector)\n"}
	} else {
		child.Require(t, 1, testsupport.Fail)
	}
	for _, line := range want {
		if !strings.Contains(child.Output, line) {
			t.Errorf("missing %q in\n%s", line, child.Output)
		}
	}
}
