package fakecmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/internal/isolation"
	"github.com/plybuild/ply-testkit/internal/testsupport"
	"github.com/plybuild/ply-testkit/process"
	"github.com/plybuild/ply-testkit/testenv"
	"github.com/plybuild/ply-testkit/wait"
)

const launcherSuiteProbe = "FAKECMD_LAUNCHER_SUITE_TEST"

// envProbe names a file where a fixture call writes whether the variable
// named by envProbeKey is set, and its value. The call reports nothing else.
const (
	envProbe    = "FAKECMD_ENV_PROBE"
	envProbeKey = "FAKECMD_ENV_PROBE_KEY"
)

func TestMain(m *testing.M) {
	if path := os.Getenv(envProbe); path != "" && len(os.Args) > 1 && os.Args[1] == dispatchFlag {
		report := "unset"
		if value, ok := os.LookupEnv(os.Getenv(envProbeKey)); ok {
			report = "set " + value
		}
		if err := os.WriteFile(path, []byte(report), 0600); err != nil {
			fmt.Fprintln(os.Stderr, "write environment probe:", err)
			os.Exit(124)
		}
	}
	Dispatch()
	process.RejectReexec("serve")
	// A missed dispatch must never run the suite recursively.
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-test.") {
		os.Exit(89)
	}
	if os.Getenv(launcherSuiteProbe) == "isolated" {
		os.Exit(testenv.IsolateMain(m.Run))
	}
	os.Exit(m.Run())
}

// symlinkedDir returns a symlink to a new directory and the physical path of
// that directory.
func symlinkedDir(t *testing.T) (link, physical string) {
	t.Helper()
	physical = testsupport.PhysicalPath(t, t.TempDir())
	link = filepath.Join(testsupport.PhysicalPath(t, t.TempDir()), "link")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	return link, physical
}

func TestReplyAndCallSurviveExit(t *testing.T) {
	args := []string{"", "--", "-test.run=X", "two words", "a\nb", "$(exit 7);'$*", "\xff"}
	for _, code := range []int{0, 23, 125, 255} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			t.Parallel()
			dir, physical := symlinkedDir(t)
			reply := Reply{Stdout: []byte{byte(code), 0xff}, Stderr: []byte{0, byte(code)}, ExitCode: code}
			f := New(t, reply)
			reply.Stdout[0]++
			reply.Stderr[0]++
			if len(f.Calls()) != 0 {
				t.Fatal("nonempty new log")
			}
			path, err := filepath.EvalSymlinks(f.Path())
			if err != nil || !filepath.IsAbs(path) {
				t.Fatalf("path %q: %v", path, err)
			}
			parentGroup := syscall.Getpgrp()
			for i, group := range []bool{false, true} {
				cmd := exec.CommandContext(t.Context(), path, args...)
				cmd.Env = []string{}
				cmd.Dir = dir
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: group}
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				out, err := cmd.Output()
				if (err != nil) != (code != 0) || cmd.ProcessState.ExitCode() != code || !bytes.Equal(out, []byte{byte(code), 0xff}) || !bytes.Equal(stderr.Bytes(), []byte{0, byte(code)}) {
					t.Fatalf("reply: %v %q %q", err, out, stderr.Bytes())
				}
				wantGroup := parentGroup
				if group {
					wantGroup = cmd.Process.Pid
				}
				want := Call{Args: args, Dir: physical, PID: cmd.Process.Pid, PGID: wantGroup}
				calls := f.Calls()
				if len(calls) != i+1 || !reflect.DeepEqual(calls[i], want) {
					t.Fatalf("calls %v, want %v", calls, want)
				}
				calls[i].Args[0] = "changed"
				if !reflect.DeepEqual(f.Calls()[i], want) {
					t.Fatal("mutable log")
				}
			}
		})
	}
}

func TestCallWithoutArgumentsRecordsEmptySlice(t *testing.T) {
	f := New(t, Reply{})
	if out, err := exec.CommandContext(t.Context(), f.Path()).CombinedOutput(); err != nil {
		t.Fatalf("run fixture: %v: %s", err, out)
	}
	calls := f.Calls()
	if len(calls) != 1 {
		t.Fatalf("recorded %d calls, want 1", len(calls))
	}
	if got := calls[0].Args; got == nil || len(got) != 0 {
		t.Fatalf("Args = %#v, want []string{}", got)
	}
}

func TestLauncherCleanupAfterSuite(t *testing.T) {
	for _, mode := range []string{"plain", "isolated"} {
		t.Run(mode, func(t *testing.T) {
			dir := t.TempDir()
			env := append(os.Environ(), launcherSuiteProbe+"="+mode, "TMPDIR="+dir, "GOTMPDIR="+dir)
			env = slices.DeleteFunc(env, func(entry string) bool {
				return strings.HasPrefix(entry, isolation.Marker+"=")
			})
			testsupport.RunTests(t, env, "TestLauncherFixtureLifetime", "TestLauncherReplacesModifiedSource").Require(t, 0, testsupport.Pass)
			entries, err := os.ReadDir(dir)
			if err != nil || len(entries) != 0 {
				t.Fatalf("temporary directory after suite: %v, %v", entries, err)
			}
		})
	}
}

func TestLauncherFixtureLifetime(t *testing.T) {
	mode := os.Getenv(launcherSuiteProbe)
	if mode == "" {
		t.Skip("run by TestLauncherCleanupAfterSuite")
	}
	var first, second string
	var launcher os.FileInfo
	suite := t
	t.Run("overlap", func(t *testing.T) {
		first = New(t, Reply{}).Path()
		file, err := os.Open(first)
		if err != nil {
			t.Fatal(err)
		}
		// Keep the original inode allocated even after the path is removed.
		suite.Cleanup(func() { file.Close() })
		launcher, err = file.Stat()
		if err != nil {
			t.Fatal(err)
		}
		t.Run("second", func(t *testing.T) {
			second = New(t, Reply{}).Path()
			info, err := os.Stat(second)
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(launcher, info) {
				t.Fatal("overlapping fixtures use different launchers")
			}
		})
		if _, err := os.Stat(second); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("second launcher after fixture cleanup: %v", err)
		}
	})
	if launcher == nil {
		t.FailNow()
	}
	if _, err := os.Stat(first); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("first launcher after fixture cleanup: %v", err)
	}
	info, err := os.Stat(New(t, Reply{}).Path())
	if err != nil {
		t.Fatal(err)
	}
	if shared, want := os.SameFile(launcher, info), mode == "isolated"; shared != want {
		t.Fatalf("launcher shared across fixture cleanup = %t, want %t", shared, want)
	}
}

func TestLauncherReplacesModifiedSource(t *testing.T) {
	if os.Getenv(launcherSuiteProbe) == "" {
		t.Skip("run by TestLauncherCleanupAfterSuite")
	}
	for _, tc := range []struct {
		name   string
		change func(string) error
	}{
		{"permissions", func(path string) error { return os.Chmod(path, 0600) }},
		{"content", func(path string) error { return os.WriteFile(path, []byte("#!/bin/sh\nprintf damaged\n"), 0700) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Use distinct launchers so one mutation cannot affect the other.
			t.Setenv("GOCOVERDIR", t.TempDir())
			first := New(t, Reply{}).Path()
			if err := tc.change(first); err != nil {
				t.Fatal(err)
			}
			next := New(t, Reply{Stdout: []byte("ready")})
			if out, err := exec.CommandContext(t.Context(), next.Path()).CombinedOutput(); err != nil || string(out) != "ready" {
				t.Errorf("run new fixture: %v: %q", err, out)
			}
			original, err := os.Stat(first)
			if err != nil {
				t.Fatal(err)
			}
			replacement, err := os.Stat(next.Path())
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(original, replacement) {
				t.Error("replacement still shares the modified inode")
			}
			later, err := os.Stat(New(t, Reply{}).Path())
			if err != nil {
				t.Fatal(err)
			}
			if !os.SameFile(replacement, later) {
				t.Error("later fixture did not reuse the replacement")
			}
		})
	}
}

func TestLauncherSharedByContent(t *testing.T) {
	t.Setenv(isolation.Marker, "outer")
	t.Setenv("GOCOVERDIR", "outer")
	fixtureInfo := func(t *testing.T) os.FileInfo {
		t.Helper()
		info, err := os.Stat(New(t, Reply{}).Path())
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	original := fixtureInfo(t)
	for _, key := range []string{isolation.Marker, "GOCOVERDIR"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "inner")
			first, second := fixtureInfo(t), fixtureInfo(t)
			if os.SameFile(original, first) || !os.SameFile(first, second) {
				t.Fatalf("unexpected launcher reuse after changing %s", key)
			}
		})
	}
	if !os.SameFile(original, fixtureInfo(t)) {
		t.Fatal("restored environment did not reuse the original launcher")
	}
}

func TestLauncherWritesFixtureWhenSourceDisappears(t *testing.T) {
	first := New(t, Reply{}).Path()
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	f := New(t, Reply{Stdout: []byte("ready")})
	if out, err := exec.CommandContext(t.Context(), f.Path()).CombinedOutput(); err != nil || string(out) != "ready" {
		t.Fatalf("run fixture: %v: %s", err, out)
	}
}

func TestLauncherFindsFixtureFromInvocationPath(t *testing.T) {
	f := New(t, Reply{Stdout: []byte("ready")})
	dir, physical := symlinkedDir(t)
	if err := os.Symlink(filepath.Dir(f.Path()), filepath.Join(dir, "fixture")); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(f.Path())
	link := filepath.Join(dir, "linked-command")
	if err := os.Symlink(f.Path(), link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(f.Path()))
	for _, path := range []string{name, filepath.Join("fixture", name), link} {
		cmd := exec.CommandContext(t.Context(), path)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ready" {
			t.Fatalf("run %q: %v: %s", path, err, out)
		}
	}
	calls := f.Calls()
	if len(calls) != 3 {
		t.Fatalf("recorded %d calls, want 3", len(calls))
	}
	for _, call := range calls {
		if call.Dir != physical {
			t.Fatalf("child directory %q, want %q", call.Dir, physical)
		}
	}
}

func TestOverlappingCallsPublishCompleteRecords(t *testing.T) {
	f := New(t, Reply{})
	cmd := func(arg string) *exec.Cmd { return exec.CommandContext(t.Context(), f.Path(), arg) }
	if out, err := cmd("first").CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("%q %v", out, err)
	}
	seen := f.Calls()
	if len(seen) != 1 || !slices.Equal(seen[0].Args, []string{"first"}) {
		t.Fatal(seen)
	}
	var children []*exec.Cmd
	for i := range 12 {
		c := cmd(fmt.Sprint(i))
		if err := c.Start(); err != nil {
			t.Error(err)
			break
		}
		children = append(children, c)
	}
	for _, c := range children {
		got := f.Calls()
		if len(got) < len(seen) || !reflect.DeepEqual(got[:len(seen)], seen) {
			t.Error("published prefix changed")
		}
		seen = got
		if err := c.Wait(); err != nil {
			t.Error(err)
		}
	}
	got := map[string]int{}
	for _, call := range f.Calls() {
		if len(call.Args) != 1 || call.PID <= 0 || call.PGID <= 0 {
			t.Fatalf("incomplete call %v", call)
		}
		got[call.Args[0]]++
	}
	if len(got) != 13 || got["first"] != 1 {
		t.Fatal(got)
	}
	for i := range 12 {
		if got[fmt.Sprint(i)] != 1 {
			t.Fatal(got)
		}
	}
}

func TestDispatchRejectsBrokenFixtureAndLeavesUnmarkedArgs(t *testing.T) {
	fixture := New(t, Reply{})
	for _, tc := range []struct {
		args []string
		code int
		text string
	}{
		{[]string{dispatchFlag, filepath.Dir(fixture.Path())}, 125, "expected -launcher-path followed by the launcher path"},
		{[]string{dispatchFlag, launcherPathFlag}, 125, "expected -launcher-path followed by the launcher path"},
		{[]string{dispatchFlag, launcherPathFlag, filepath.Join(t.TempDir(), "absent")}, 125, "resolve launcher path"},
		{[]string{"serve"}, 1, "test binary refuses"},
		{[]string{"unmarked"}, 89, ""},
	} {
		child := testsupport.Run(t, nil, tc.args...)
		if child.ExitCode != tc.code || !strings.Contains(child.Output, tc.text) || tc.text == "" && child.Output != "" {
			t.Fatalf("%v: exit code %d: %q", tc.args, child.ExitCode, child.Output)
		}
	}
}

// callVariable runs the fixture with env and reports whether the call got
// the variable key, and its value. Only that variable leaves the call.
func callVariable(t *testing.T, f *Command, key string, env ...string) (value string, ok bool) {
	t.Helper()
	probe := filepath.Join(t.TempDir(), "variable")
	cmd := exec.CommandContext(t.Context(), f.Path())
	cmd.Env = append(env, envProbe+"="+probe, envProbeKey+"="+key)
	if out, err := cmd.CombinedOutput(); err != nil || len(out) != 0 {
		t.Fatalf("run fixture: %v: %q", err, out)
	}
	data, err := os.ReadFile(probe)
	if err != nil {
		t.Fatal(err)
	}
	if value, ok = strings.CutPrefix(string(data), "set "); !ok {
		return "", false
	}
	return value, true
}

func TestLauncherQuotesFixturePathAndValues(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a'b $x")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", dir)
	t.Setenv("GOTMPDIR", dir)
	// The launcher passes GOCOVERDIR to a call that lacks it.
	t.Setenv("GOCOVERDIR", dir)
	t.Run("quoted", func(t *testing.T) {
		f := New(t, Reply{})
		if !strings.Contains(f.Path(), "a'b $x") {
			t.Fatalf("unquoted fixture path %s", f.Path())
		}
		if out, err := exec.CommandContext(t.Context(), f.Path()).CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("%q %v", out, err)
		}
		if value, ok := callVariable(t, f, "GOCOVERDIR"); !ok || value != dir {
			t.Fatalf("call got GOCOVERDIR %q (set %v), want %q", value, ok, dir)
		}
	})
}

func TestLauncherSetsGORACEOnlyWhenUnset(t *testing.T) {
	f := New(t, Reply{})
	for _, tc := range []struct {
		name string
		env  []string
		want string
	}{
		{"unset", nil, "atexit_sleep_ms=0"},
		{"set", []string{"GORACE=halt_on_error=1"}, "halt_on_error=1"},
		{"empty", []string{"GORACE="}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if value, ok := callVariable(t, f, "GORACE", tc.env...); !ok || value != tc.want {
				t.Fatalf("call got GORACE %q (set %v), want %q", value, ok, tc.want)
			}
		})
	}
}

func TestCallsRejectDamagedRecordsAndIgnoreUnpublishedWrites(t *testing.T) {
	complete := Call{Args: []string{}, Dir: "/", PID: 1, PGID: 1}
	for _, tc := range []struct {
		fault  string
		record string // the damaged record, or empty for the log itself
		damage func(path string) error
		detail string
	}{
		{"truncated", recordName(0), func(path string) error { return os.WriteFile(path, []byte("partial"), 0600) }, ""},
		{"missing PID", recordName(0), func(path string) error { return writeValue(path, Call{Dir: "/", PGID: 1}) }, "incomplete process identity or directory"},
		{"missing PGID", recordName(0), func(path string) error { return writeValue(path, Call{Dir: "/", PID: 1}) }, "incomplete process identity or directory"},
		{"relative directory", recordName(0), func(path string) error { return writeValue(path, Call{Dir: "relative", PID: 1, PGID: 1}) }, "incomplete process identity or directory"},
		{"gap before record", recordName(1), func(path string) error { return writeValue(path, complete) }, "unexpected record name"},
		{"unexpected name", "record", func(path string) error { return writeValue(path, complete) }, "unexpected record name"},
		{"missing log", "", os.Remove, "open "},
	} {
		t.Run(tc.fault, func(t *testing.T) {
			f := New(t, Reply{})
			if err := os.WriteFile(filepath.Join(f.dir, "pending"), []byte("partial"), 0600); err != nil {
				t.Fatal(err)
			}
			if calls := f.Calls(); len(calls) != 0 {
				t.Fatalf("unpublished call returned: %v", calls)
			}
			path := filepath.Join(f.dir, "calls", tc.record)
			if err := tc.damage(path); err != nil {
				t.Fatal(err)
			}
			// Only the expected failure is caught; the setup above reports to t.
			message, failed := testsupport.CatchFatal(t, func(tb testing.TB) { (&Command{t: tb, dir: f.dir}).Calls() })
			if want := "fakecmd.Calls: " + path + ": " + tc.detail; !failed || !strings.HasPrefix(message, want) {
				t.Errorf("damaged log: failed %v: %q, want prefix %q", failed, message, want)
			}
		})
	}
}

func TestDispatchRejectsInvalidStoredExitStatus(t *testing.T) {
	for _, code := range []int{-1, 256} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			f := New(t, Reply{})
			if err := writeValue(filepath.Join(f.dir, "reply"), Reply{Stdout: []byte("reply"), ExitCode: code}); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), f.Path())
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, _ := cmd.Output()
			want := fmt.Sprintf("fakecmd: read reply: invalid exit code %d\n", code)
			if exit := cmd.ProcessState.ExitCode(); exit != 125 || len(out) != 0 || stderr.String() != want {
				t.Fatalf("exit code %d, stdout %q, stderr %q, want 125, no stdout and %q", exit, out, stderr.String(), want)
			}
			if calls := f.Calls(); len(calls) != 0 {
				t.Fatalf("rejected call recorded: %v", calls)
			}
		})
	}
}

func TestNewRejectsInvalidExitStatus(t *testing.T) {
	for _, code := range []int{-1, 256} {
		message, failed := testsupport.CatchFatal(t, func(t testing.TB) { New(t, Reply{ExitCode: code}) })
		if !failed || message != fmt.Sprintf("fakecmd.New: exit code %d outside 0..255", code) {
			t.Errorf("exit code %d: failed %v: %q", code, failed, message)
		}
	}
}

// recordDraftWait bounds how long a call may take to write the draft prefix.
const recordDraftWait = 30 * time.Second

// pauseCallInRecord starts a call of f and returns the start of its record
// draft, with the log lock held. The draft is a FIFO the call cannot finish
// writing: its argument is larger than a pipe holds. The caller kills the
// call; exited closes once the call is reaped. The helper fails if the call
// exits first or the draft prefix is incomplete after recordDraftWait.
// A cleanup kills and reaps the call in every case.
func pauseCallInRecord(t testing.TB, f *Command) (cmd *exec.Cmd, exited <-chan struct{}, draft []byte) {
	t.Helper()
	pending := filepath.Join(f.dir, "pending")
	if err := syscall.Mkfifo(pending, 0600); err != nil {
		t.Fatal(err)
	}
	// With the FIFO open for reading and writing, neither this open nor the
	// call's open for writing waits for the other end.
	file, err := os.OpenFile(pending, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	fd := int(file.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		t.Fatal(err)
	}
	cmd = exec.CommandContext(t.Context(), f.Path(), strings.Repeat("x", 256<<10))
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(waited)
	}()
	t.Cleanup(func() {
		cmd.Process.Kill()
		<-waited
	})
	draft = make([]byte, 100)
	var received int
	var readErr error
	wait.Until(t, "the call to write its draft prefix or exit", recordDraftWait, func() (bool, string) {
		// Observe exit before reading so the last read can see bytes
		// written just before the call exited.
		var callExited bool
		select {
		case <-waited:
			callExited = true
		default:
		}
		n, err := syscall.Read(fd, draft[received:])
		if n > 0 {
			received += n
		}
		if err != nil && err != syscall.EAGAIN && err != syscall.EINTR {
			readErr = err
			return true, ""
		}
		if received == len(draft) || (callExited && n <= 0 && err != syscall.EINTR) {
			return true, ""
		}
		return false, fmt.Sprintf("read %d of %d bytes", received, len(draft))
	})
	if readErr != nil {
		t.Fatalf("read record draft: %v", readErr)
	}
	select {
	case <-waited:
		t.Fatalf("call exited (%v) after writing %d of %d record draft bytes", waitErr, received, len(draft))
	default:
	}
	return cmd, waited, draft
}

func TestPauseCallInRecordReportsCallThatExitsFirst(t *testing.T) {
	f := New(t, Reply{})
	// A call with an invalid stored exit code exits before it records.
	if err := writeValue(filepath.Join(f.dir, "reply"), Reply{ExitCode: 256}); err != nil {
		t.Fatal(err)
	}
	message, failed := testsupport.CatchFatal(t, func(tb testing.TB) { pauseCallInRecord(tb, f) })
	if want := "call exited (exit status 125) after writing 0 of 100 record draft bytes"; !failed || message != want {
		t.Fatalf("failed %v: %q, want %q", failed, message, want)
	}
}

func TestPauseCallInRecordReportsIncompleteDraft(t *testing.T) {
	f := &Command{dir: testsupport.PhysicalPath(t, t.TempDir())}
	pending := filepath.Join(f.dir, "pending")
	script := "#!/bin/sh\nprintf x > " + quote(pending) + " || exit 124\nexit 125\n"
	if err := os.WriteFile(f.Path(), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	message, failed := testsupport.CatchFatal(t, func(tb testing.TB) { pauseCallInRecord(tb, f) })
	if want := "call exited (exit status 125) after writing 1 of 100 record draft bytes"; !failed || message != want {
		t.Fatalf("failed %v: %q, want %q", failed, message, want)
	}
}

func TestKilledCallPublishesNothingAndLaterCallsRecord(t *testing.T) {
	f := New(t, Reply{})
	cmd, exited, partial := pauseCallInRecord(t, f)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-exited
	// Leave the partial draft a killed call writes to a regular file.
	pending := filepath.Join(f.dir, "pending")
	if err := os.Remove(pending); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pending, partial, 0600); err != nil {
		t.Fatal(err)
	}
	if calls := f.Calls(); len(calls) != 0 {
		t.Fatalf("killed call published %d records", len(calls))
	}
	if out, err := exec.CommandContext(t.Context(), f.Path(), "later").CombinedOutput(); err != nil {
		t.Fatalf("later call: %v: %q", err, out)
	}
	if calls := f.Calls(); len(calls) != 1 || !slices.Equal(calls[0].Args, []string{"later"}) {
		t.Fatalf("calls %v, want only the later call", calls)
	}
}

func TestCallsWaitForCallBeingRecorded(t *testing.T) {
	f := New(t, Reply{})
	// Hold the log lock as a call that is writing its record does.
	log, err := lockLog(filepath.Join(f.dir, "calls"), syscall.LOCK_EX)
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	got := make(chan []Call, 1)
	go func() { got <- f.Calls() }()
	var returned []Call
	var early bool
	wait.Until(t, "Calls to wait for the log lock or return", 10*time.Second, func() (bool, string) {
		select {
		case returned = <-got:
			early = true
			return true, "returned"
		default:
		}
		if waitingForLock() {
			return true, "waiting for the lock"
		}
		return false, "running"
	})
	if early {
		t.Fatalf("Calls returned %v while a call held the log lock", returned)
	}
	want := Call{Args: []string{"recorded"}, Dir: "/", PID: 1, PGID: 1}
	if err := writeValue(filepath.Join(f.dir, "calls", recordName(0)), want); err != nil {
		t.Fatal(err)
	}
	log.Close()
	if calls := <-got; len(calls) != 1 || !reflect.DeepEqual(calls[0], want) {
		t.Fatalf("calls %v, want [%v]", calls, want)
	}
}

// waitingForLock reports whether a goroutine of this process waits in Calls
// for the log lock.
func waitingForLock() bool {
	buf := make([]byte, 1<<20)
	buf = buf[:runtime.Stack(buf, true)]
	for stack := range strings.SplitSeq(string(buf), "\n\n") {
		if strings.Contains(stack, "syscall.Flock(") && strings.Contains(stack, "fakecmd.(*Command).Calls(") {
			return true
		}
	}
	return false
}
