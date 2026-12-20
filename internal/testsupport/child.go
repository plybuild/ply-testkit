// Package testsupport holds helpers shared by this module's own tests.
package testsupport

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// Verdict is the result the testing package prints for a test that ran.
type Verdict string

const (
	Pass Verdict = "PASS"
	Fail Verdict = "FAIL"
)

// Child is a finished run of this test binary in a child process.
type Child struct {
	Output   string // combined standard output and standard error
	ExitCode int    // -1 when a signal ended the child
	tests    []string
}

// TestCommand returns an unstarted command that runs exactly the named
// top-level tests of this test binary, verbosely. Use it for a child the
// test talks to while it runs; otherwise use RunTests. Its Env is Env(nil);
// a caller that replaces Env passes the new environment through Env.
func TestCommand(ctx context.Context, tests ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^("+strings.Join(tests, "|")+")$", "-test.v")
	cmd.Env = Env(nil)
	return cmd
}

// Env returns env, or this process's environment when env is nil, with
// GORACE=atexit_sleep_ms=0 added unless env sets GORACE. A child built
// with the race detector otherwise sleeps for a second before it exits.
func Env(env []string) []string {
	if env == nil {
		env = os.Environ()
	}
	if slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "GORACE=") }) {
		return env
	}
	return append(slices.Clip(env), "GORACE=atexit_sleep_ms=0")
}

// RunTests runs the named top-level tests of this test binary in a child
// process and waits for it. The child gets Env(env). Call Require on the result: a child that ran none of the
// tests still exits with 0.
func RunTests(t testing.TB, env []string, tests ...string) Child {
	t.Helper()
	child := run(t, TestCommand(t.Context(), tests...), env)
	child.tests = tests
	return child
}

// Run runs this test binary in a child process with arguments that TestMain
// handles before the tests, such as an application command, and waits for
// it. The child gets Env(env).
func Run(t testing.TB, env []string, args ...string) Child {
	t.Helper()
	return run(t, exec.CommandContext(t.Context(), os.Args[0], args...), env)
}

func run(t testing.TB, cmd *exec.Cmd, env []string) Child {
	t.Helper()
	cmd.Env = Env(env)
	out, err := cmd.CombinedOutput()
	if cmd.ProcessState == nil {
		t.Fatalf("run %q: %v", cmd.Args, err)
	}
	return Child{Output: string(out), ExitCode: cmd.ProcessState.ExitCode()}
}

// Require fails t unless the child exited with code and reported verdict for
// every test RunTests named. A test that did not run, or was skipped, has
// reported neither verdict.
func (c Child) Require(t testing.TB, code int, verdict Verdict) {
	t.Helper()
	if c.ExitCode != code {
		t.Fatalf("child exited with %d, want %d\n%s", c.ExitCode, code, c.Output)
	}
	for _, name := range c.tests {
		// A subtest's verdict is indented; only the test's own starts a line.
		if !strings.Contains("\n"+c.Output, "\n--- "+string(verdict)+": "+name+" (") {
			t.Fatalf("child did not report --- %s: %s\n%s", verdict, name, c.Output)
		}
	}
}
