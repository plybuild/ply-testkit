package fakecmd

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/plybuild/ply-testkit/internal/isolation"
	"github.com/plybuild/ply-testkit/process"
	"github.com/plybuild/ply-testkit/testenv"
)

const launcherSuiteProbe = "FAKECMD_LAUNCHER_SUITE_TEST"

func TestMain(m *testing.M) {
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

func TestReplyAndCallSurviveExit(t *testing.T) {
	args := []string{"", "--", "-test.run=X", "two words", "a\nb", "$(exit 7);'$*", "\xff"}
	for _, code := range []int{0, 23, 125, 255} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			physical, err := filepath.EvalSymlinks(dir)
			if err != nil {
				t.Fatal(err)
			}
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
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestLauncher(FixtureLifetime|ReplacesModifiedSource)$")
			cmd.Env = append(cmd.Environ(), launcherSuiteProbe+"="+mode, "TMPDIR="+dir, "GOTMPDIR="+dir)
			cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
				return strings.HasPrefix(entry, isolation.Marker+"=")
			})
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("run fixture suite: %v: %s", err, out)
			}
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
	dir := t.TempDir()
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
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
		out, err := exec.CommandContext(t.Context(), os.Args[0], tc.args...).CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != tc.code || !strings.Contains(string(out), tc.text) || tc.text == "" && len(out) != 0 {
			t.Fatalf("%v: %q %v", tc.args, out, err)
		}
	}
}

func TestLauncherQuotesFixturePath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a'b $x")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", dir)
	t.Setenv("GOTMPDIR", dir)
	t.Run("quoted", func(t *testing.T) {
		f := New(t, Reply{})
		if !strings.Contains(f.Path(), "a'b $x") {
			t.Fatalf("unquoted fixture path %s", f.Path())
		}
		if out, err := exec.CommandContext(t.Context(), f.Path()).CombinedOutput(); err != nil || len(out) != 0 {
			t.Fatalf("%q %v", out, err)
		}
	})
}

type recordedFailure struct {
	*testing.T
	message string
}

func (r *recordedFailure) Fatalf(format string, args ...any) {
	r.message = fmt.Sprintf(format, args...)
	r.SkipNow()
}

func TestCallsRejectDamagedRecordsAndIgnoreUnpublishedWrites(t *testing.T) {
	for _, fault := range []string{"truncated", "missing PID", "missing PGID", "missing log"} {
		t.Run(fault, func(t *testing.T) {
			r := &recordedFailure{}
			t.Run("read", func(t *testing.T) {
				r.T = t
				f := New(r, Reply{})
				if err := os.WriteFile(filepath.Join(f.dir, "pending"), []byte("partial"), 0600); err != nil {
					t.Fatal(err)
				}
				if len(f.Calls()) != 0 {
					t.Fatal("unpublished call returned")
				}
				log := filepath.Join(f.dir, "calls")
				path := filepath.Join(log, recordName(0))
				var err error
				switch fault {
				case "truncated":
					err = os.WriteFile(path, []byte("partial"), 0600)
				case "missing PID":
					err = writeValue(path, Call{Dir: f.dir, PGID: 1})
				case "missing PGID":
					err = writeValue(path, Call{Dir: f.dir, PID: 1})
				case "missing log":
					err = os.Remove(log)
				}
				if err != nil {
					t.Fatal(err)
				}
				f.Calls()
				t.Error("accepted damaged log")
			})
			if !strings.Contains(r.message, "fakecmd.Calls:") || !strings.Contains(r.message, "/calls") {
				t.Error(r.message)
			}
		})
	}
}

func TestNewRejectsInvalidExitStatus(t *testing.T) {
	for _, code := range []int{-1, 256} {
		r := &recordedFailure{}
		t.Run(fmt.Sprint(code), func(t *testing.T) { r.T = t; New(r, Reply{ExitCode: code}); t.Error("accepted invalid exit status") })
		if r.message != fmt.Sprintf("fakecmd.New: exit code %d outside 0..255", code) {
			t.Error(r.message)
		}
	}
}
