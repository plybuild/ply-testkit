package budget

import (
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

const childEnv = "TEST_BUDGET_CHILD"

// isChild reports whether this process runs the body of the calling test on
// behalf of a parent test that inspects its result.
func isChild() bool { return os.Getenv(childEnv) == "1" }

// runChild runs the current test in a child process. The test body measures
// inside synctest there, so durations are exact.
func runChild(t *testing.T) (string, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.v")
	cmd.Env = append(os.Environ(), childEnv+"=1", "GORACE=atexit_sleep_ms=0")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func judgedOnly(t *testing.T) {
	t.Helper()
	if raceEnabled && !isChild() {
		t.Skip("budgets are not judged under the race detector; TestBudgetUnderRaceRunsAndDoesNotJudge covers this build")
	}
}

func TestBudgetFailsScenarioOverLimit(t *testing.T) {
	judgedOnly(t)
	if isChild() {
		synctest.Test(t, func(t *testing.T) {
			New(t, time.Second).Measure("fetch manifest", func() { time.Sleep(1200 * time.Millisecond) })
		})
		return
	}
	log, err := runChild(t)
	if err == nil || !strings.Contains(log, "fetch manifest: n=1 max=1.2s budget 1s") || !strings.Contains(log, "fetch manifest exceeded its budget by 200ms") {
		t.Fatalf("expected budget failure: %v\n%s", err, log)
	}
}

func TestBudgetKeepsMaximumPerScenario(t *testing.T) {
	if isChild() {
		synctest.Test(t, func(t *testing.T) {
			b := New(t, time.Second)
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
		})
		return
	}
	log, err := runChild(t)
	verdict := ""
	if raceEnabled {
		verdict = " (not judged under the race detector)"
	}
	for _, want := range []string{"list: n=4 max=400ms budget 1s" + verdict + "\n", "detail: n=4 max=1.4s budget 1s" + verdict + "\n"} {
		if !strings.Contains(log, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(log, ": n=") != 2 || strings.Contains(log, "list exceeded") {
		t.Fatalf("expected one line per scenario and list within budget: %v\n%s", err, log)
	}
	if raceEnabled {
		if err != nil || strings.Contains(log, "exceeded") {
			t.Fatalf("judged under the race detector: %v\n%s", err, log)
		}
	} else if err == nil || !strings.Contains(log, "detail exceeded its budget by 400ms") {
		t.Fatalf("expected detail over budget: %v\n%s", err, log)
	}
}

func TestBudgetRecordsRequestThatFails(t *testing.T) {
	judgedOnly(t)
	if isChild() {
		synctest.Test(t, func(t *testing.T) {
			New(t, time.Second).Measure("fetch manifest", func() {
				time.Sleep(600 * time.Millisecond)
				t.Fatal("request failed")
			})
		})
		return
	}
	log, err := runChild(t)
	if err == nil || !strings.Contains(log, "request failed") || !strings.Contains(log, "fetch manifest: n=1 max=600ms budget 1s") || strings.Contains(log, "exceeded") {
		t.Fatalf("missing failed request duration: %v\n%s", err, log)
	}
}

func TestBudgetObserveCountsCallerDuration(t *testing.T) {
	judgedOnly(t)
	if isChild() {
		b := New(t, time.Second)
		b.Observe("list headers", 300*time.Millisecond)
		b.Observe("list headers", 1500*time.Millisecond)
		return
	}
	log, err := runChild(t)
	if err == nil || !strings.Contains(log, "list headers: n=2 max=1.5s budget 1s") || !strings.Contains(log, "list headers exceeded its budget by 500ms") {
		t.Fatalf("expected observed duration over budget: %v\n%s", err, log)
	}
}

func TestBudgetUnderRaceRunsAndDoesNotJudge(t *testing.T) {
	if !raceEnabled {
		t.Skip("covers the race detector build")
	}
	if isChild() {
		synctest.Test(t, func(t *testing.T) {
			New(t, time.Second).Measure("fetch manifest", func() {
				t.Log("request ran")
				time.Sleep(1200 * time.Millisecond)
			})
		})
		return
	}
	log, err := runChild(t)
	if err != nil || !strings.Contains(log, "request ran") || !strings.Contains(log, "fetch manifest: n=1 max=1.2s budget 1s (not judged under the race detector)") {
		t.Fatalf("expected request to run unjudged: %v\n%s", err, log)
	}
}
