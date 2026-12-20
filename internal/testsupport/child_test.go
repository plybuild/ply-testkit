package testsupport

import (
	"fmt"
	"os"
	"strings"
	"testing"
)

const bodyEnv = "TESTSUPPORT_BODY"

func TestMain(m *testing.M) {
	if len(os.Args) == 2 && os.Args[1] == "application-command" {
		fmt.Println("handled before the tests")
		os.Exit(7)
	}
	if len(os.Args) == 2 && os.Args[1] == "print-gorace" {
		printGORACE()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestPassingBody(t *testing.T) {
	t.Run("subtest", func(t *testing.T) {})
}

func TestFailingBody(t *testing.T) {
	if os.Getenv(bodyEnv) != "run" {
		t.Skip("child process")
	}
	t.Run("passing subtest", func(t *testing.T) {})
	t.Fatal("body failed")
}

func TestGORACEBody(t *testing.T) {
	if os.Getenv(bodyEnv) != "gorace" {
		t.Skip("child process")
	}
	printGORACE()
}

func printGORACE() {
	value, ok := os.LookupEnv("GORACE")
	fmt.Printf("GORACE set %t %q\n", ok, value)
}

func childEnv() []string { return append(os.Environ(), bodyEnv+"=run") }

func TestRequireAcceptsBodiesThatRan(t *testing.T) {
	RunTests(t, nil, "TestPassingBody").Require(t, 0, Pass)
	RunTests(t, childEnv(), "TestFailingBody").Require(t, 1, Fail)
}

func TestRequireRejectsBodyThatDidNotRun(t *testing.T) {
	for _, tc := range []struct {
		name    string
		env     []string
		tests   []string
		code    int
		verdict Verdict
		want    string
	}{
		{"no test with that name", nil, []string{"TestRenamedBody"}, 0, Pass, "did not report --- PASS: TestRenamedBody"},
		{"one of two names matches no test", nil, []string{"TestPassingBody", "TestRenamedBody"}, 0, Pass, "did not report --- PASS: TestRenamedBody"},
		{"skipped body", nil, []string{"TestFailingBody"}, 0, Pass, "did not report --- PASS: TestFailingBody"},
		{"failing body", childEnv(), []string{"TestFailingBody"}, 0, Pass, "child exited with 1, want 0"},
		{"passing body expected to fail", nil, []string{"TestPassingBody"}, 1, Fail, "child exited with 0, want 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := RunTests(t, tc.env, tc.tests...)
			message, failed := CatchFatal(t, func(t testing.TB) { child.Require(t, tc.code, tc.verdict) })
			if !failed || !strings.Contains(message, tc.want) || !strings.Contains(message, child.Output) {
				t.Fatalf("failed %v: %q", failed, message)
			}
		})
	}
}

func TestRequireIgnoresVerdictsThatAreNotTheTestsOwn(t *testing.T) {
	for name, output := range map[string]string{
		"subtest":         "=== RUN   TestBody\n    --- PASS: TestBody/sub (0.00s)\nPASS\n",
		"longer name":     "--- PASS: TestBodyOther (0.00s)\nPASS\n",
		"quoted in a log": "    body_test.go:1: --- PASS: TestBody (0.00s)\nPASS\n",
		"other verdict":   "--- SKIP: TestBody (0.00s)\nPASS\n",
	} {
		t.Run(name, func(t *testing.T) {
			child := Child{Output: output, tests: []string{"TestBody"}}
			message, failed := CatchFatal(t, func(t testing.TB) { child.Require(t, 0, Pass) })
			if !failed || !strings.Contains(message, "did not report --- PASS: TestBody") {
				t.Fatalf("failed %v: %q", failed, message)
			}
		})
	}
	Child{Output: "=== RUN   TestBody\n--- PASS: TestBody (0.00s)\nPASS\n", tests: []string{"TestBody"}}.Require(t, 0, Pass)
}

func TestRunReturnsOutputAndExitCode(t *testing.T) {
	child := Run(t, nil, "application-command")
	if child.ExitCode != 7 || child.Output != "handled before the tests\n" {
		t.Fatalf("exit code %d, output %q", child.ExitCode, child.Output)
	}
}

func TestChildUsesGivenEnvironment(t *testing.T) {
	t.Setenv(bodyEnv, "run")
	RunTests(t, nil, "TestFailingBody").Require(t, 1, Fail)
	RunTests(t, []string{}, "TestPassingBody").Require(t, 0, Pass)
	message, failed := CatchFatal(t, func(t testing.TB) { RunTests(t, []string{}, "TestFailingBody").Require(t, 1, Fail) })
	if !failed || !strings.Contains(message, "child exited with 0, want 1") {
		t.Fatalf("empty environment reached the body: failed %v: %q", failed, message)
	}
}

func TestChildrenSkipRaceExitSleepUnlessGORACEIsSet(t *testing.T) {
	t.Setenv(bodyEnv, "gorace")
	t.Setenv("GORACE", "")
	if err := os.Unsetenv("GORACE"); err != nil {
		t.Fatal(err)
	}
	const fallback = `GORACE set true "atexit_sleep_ms=0"`
	check := func(t *testing.T, how, output, want string) {
		t.Helper()
		if !strings.Contains(output, want+"\n") {
			t.Errorf("%s: want %s in\n%s", how, want, output)
		}
	}
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"inherited environment", nil, fallback},
		{"environment without GORACE", []string{bodyEnv + "=gorace"}, fallback},
		{"GORACE set", []string{bodyEnv + "=gorace", "GORACE=halt_on_error=1"}, `GORACE set true "halt_on_error=1"`},
		{"GORACE empty", []string{bodyEnv + "=gorace", "GORACE="}, `GORACE set true ""`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			child := RunTests(t, tc.env, "TestGORACEBody")
			child.Require(t, 0, Pass)
			check(t, "RunTests", child.Output, tc.want)
			check(t, "Run", Run(t, tc.env, "print-gorace").Output, tc.want)
		})
	}
	t.Run("TestCommand", func(t *testing.T) {
		out, err := TestCommand(t.Context(), "TestGORACEBody").CombinedOutput()
		if err != nil {
			t.Fatalf("child: %v\n%s", err, out)
		}
		check(t, "TestCommand", string(out), fallback)
	})
}
