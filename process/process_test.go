//go:build unix

package process

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/plybuild/ply-testkit/internal/testsupport"
	"github.com/plybuild/ply-testkit/wait"
)

func TestMain(m *testing.M) {
	RejectReexec("serve")
	if os.Getenv("TEST_GUARD_CHILD") == "1" {
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestRejectReexecStopsApplicationCommand(t *testing.T) {
	child := testsupport.Run(t, append(os.Environ(), "TEST_GUARD_CHILD=1"), "serve")
	if child.ExitCode == 0 || !strings.Contains(child.Output, "serve") {
		t.Fatalf("guard: exit code %d: %s", child.ExitCode, child.Output)
	}
}

func TestCleanupRemovesWholeGroup(t *testing.T) {
	var pgid int
	t.Run("group", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "ready")
		cmd := exec.Command("sh", "-c", `sleep 120 & echo "$!" > "$1.new" && mv "$1.new" "$1" && wait`, "sh", path)
		Start(t, cmd)
		pgid = cmd.Process.Pid
		wait.File(t, path, 10*time.Second)
		if group, err := syscall.Getpgid(pgid); err != nil || group != pgid {
			t.Fatalf("group = %d, %v", group, err)
		}
	})
	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group %d: %v", pgid, err)
	}
}

func TestStartPreservesArgvEnvironmentAndFiles(t *testing.T) {
	first, second := extraFile(t, "first"), extraFile(t, "second")
	cmd := testsupport.TestCommand(t.Context(), "TestReadStartCommandInputs")
	cmd.Cancel = nil
	cmd.Args[0] = "caller-selected-argv0"
	cmd.Env = testsupport.Env([]string{"TEST_READ_START_INPUTS=1", "TEST_START_VALUE=one two"})
	cmd.ExtraFiles = []*os.File{first, second}
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	g := Start(t, cmd)
	if state := g.Wait(10 * time.Second); !state.Success() {
		t.Fatalf("leader %d: %v", cmd.Process.Pid, state)
	}
}

func extraFile(t *testing.T, content string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), "input")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

func TestReadStartCommandInputs(t *testing.T) {
	if os.Getenv("TEST_READ_START_INPUTS") != "1" {
		t.Skip("helper test")
	}
	if os.Args[0] != "caller-selected-argv0" {
		t.Fatalf("argv[0] = %q", os.Args[0])
	}
	wantEnv := testsupport.Env([]string{"TEST_READ_START_INPUTS=1", "TEST_START_VALUE=one two"})
	if env := os.Environ(); !slices.Equal(env, wantEnv) {
		t.Fatalf("environment = %q, want %q", env, wantEnv)
	}
	for i, want := range []string{"first", "second"} {
		f := os.NewFile(uintptr(3+i), want)
		data, err := io.ReadAll(f)
		f.Close()
		if err != nil || string(data) != want {
			t.Fatalf("fd %d read %q, %v, want %q", 3+i, data, err, want)
		}
	}
}

func TestWaitGoneWaitsForDescendantAfterLeaderExit(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	cmd := exec.Command("sh", "-c", `cat <&3 &`)
	cmd.ExtraFiles = []*os.File{r}
	Start(t, cmd).Wait(10 * time.Second)
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) {
		WaitGone(t, cmd.Process.Pid, 0)
	})
	if !failed || !strings.Contains(message, "group still exists") {
		t.Fatalf("WaitGone with blocked descendant: failed %v: %q", failed, message)
	}
	w.Close()
	WaitGone(t, cmd.Process.Pid, 10*time.Second)
}

// waitForZombie waits until pid has exited without reaping it.
func waitForZombie(t *testing.T, pid int) {
	t.Helper()
	wait.Until(t, "exited leader", 10*time.Second, func() (bool, string) {
		data, err := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			return false, err.Error()
		}
		state := strings.TrimSpace(string(data))
		return strings.HasPrefix(state, "Z"), state
	})
}

func TestCleanupAfterLeaderExit(t *testing.T) {
	var pid int
	t.Run("leader", func(t *testing.T) {
		cmd := exec.Command("true")
		g := Start(t, cmd)
		pid = cmd.Process.Pid
		g.Wait(10 * time.Second)
	})
	if err := syscall.Kill(-pid, 0); err != syscall.ESRCH {
		t.Fatalf("group %d: %v", pid, err)
	}
}

func TestCleanupKillsOrphanedChild(t *testing.T) {
	var child int
	t.Run("orphan", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "child")
		cmd := exec.Command("sh", "-c", `sleep 120 & echo "$!" > "$1.new" && mv "$1.new" "$1"`, "sh", path)
		Start(t, cmd).Wait(10 * time.Second)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		child, err = strconv.Atoi(strings.TrimSpace(string(data)))
		if err != nil || child <= 0 {
			t.Fatalf("child pid %q", data)
		}
		if group, err := syscall.Getpgid(child); err != nil || group != cmd.Process.Pid {
			t.Fatalf("child group %d: %v", group, err)
		}
	})
	if child > 0 {
		if err := syscall.Kill(child, 0); err != syscall.ESRCH {
			t.Fatalf("orphan %d: %v", child, err)
		}
	}
}

func TestWaitReturnsExitStatusRepeatedly(t *testing.T) {
	var pgid int
	t.Run("leader", func(t *testing.T) {
		cmd := exec.Command("sh", "-c", "exit 3")
		g := Start(t, cmd)
		pgid = cmd.Process.Pid
		state := g.Wait(10 * time.Second)
		if state.ExitCode() != 3 {
			t.Fatalf("exit code %d", state.ExitCode())
		}
		if again := g.Wait(0); again != state {
			t.Fatalf("second Wait returned %v, want %v", again, state)
		}
	})
	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group %d: %v", pgid, err)
	}
}

func TestWaitReportsSignalledLeader(t *testing.T) {
	cmd := exec.Command("sleep", "120")
	g := Start(t, cmd)
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	status := g.Wait(10 * time.Second).Sys().(syscall.WaitStatus)
	if !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Fatalf("status %v", status)
	}
}

func TestWaitFailsAtLimitAndCleanupStillRemovesGroup(t *testing.T) {
	var pgid int
	var message string
	var failed bool
	t.Run("leader", func(t *testing.T) {
		message, failed = testsupport.CatchFatal(t, func(t testing.TB) {
			cmd := exec.Command("sleep", "120")
			g := Start(t, cmd)
			pgid = cmd.Process.Pid
			g.Wait(50 * time.Millisecond)
		})
	})
	if !failed || !strings.Contains(message, "50ms") {
		t.Fatalf("Wait while the leader was running: failed %v: %q", failed, message)
	}
	if err := syscall.Kill(-pgid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("group %d: %v", pgid, err)
	}
}

func TestExitedTracksLeader(t *testing.T) {
	stdin, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer release.Close()
	cmd := exec.Command("cat")
	cmd.Stdin = stdin
	g := Start(t, cmd)
	if g.Exited() {
		t.Fatal("leader reported exited while reading its input")
	}
	release.Close()
	wait.Until(t, "leader to exit", 10*time.Second, func() (bool, string) {
		return g.Exited(), fmt.Sprintf("exited=%v", g.Exited())
	})
}

// startProductGroup starts a group the way a program under test does, without
// Start. Unless the test has reaped the leader itself, cleanup kills the
// group and reaps the leader. A test that reaps it also confirms the group
// is gone, after which its ID may belong to another group.
func startProductGroup(t *testing.T, name string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if cmd.ProcessState != nil {
			return
		}
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		cmd.Wait()
	})
	return cmd
}

func TestWaitGoneLeavesLiveGroupAlone(t *testing.T) {
	cmd := startProductGroup(t, "sleep", "120")
	pgid := cmd.Process.Pid
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) { WaitGone(t, pgid, 20*time.Millisecond) })
	if !failed || !strings.Contains(message, strconv.Itoa(pgid)) || !strings.Contains(message, "group still exists") {
		t.Fatalf("WaitGone while the group was alive: failed %v: %q", failed, message)
	}
	if err := syscall.Kill(pgid, 0); err != nil {
		t.Fatalf("WaitGone disturbed the group: %v", err)
	}
}

func TestWaitGoneTreatsZombieOnlyGroupAsPresent(t *testing.T) {
	cmd := startProductGroup(t, "true")
	pgid := cmd.Process.Pid
	waitForZombie(t, pgid)
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) { WaitGone(t, pgid, 20*time.Millisecond) })
	if !failed || !strings.Contains(message, strconv.Itoa(pgid)) || !strings.Contains(message, "timed out") || !strings.Contains(message, "EPERM") {
		t.Fatalf("WaitGone while the leader was unreaped: failed %v: %q", failed, message)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	WaitGone(t, pgid, 10*time.Second)
}

func TestCleanupSkipsKillAfterWaitGone(t *testing.T) {
	var sent signals
	t.Run("group", func(t *testing.T) {
		cmd := exec.Command("true")
		g := Start(t, cmd)
		g.Wait(10 * time.Second)
		WaitGone(t, cmd.Process.Pid, 10*time.Second)
		g.kill = sent.kill
	})
	if len(sent.sent) != 0 {
		t.Fatalf("cleanup signalled a group ID that may have been reused: %v", sent.sent)
	}
}

// signals records the signals cleanup decides to send instead of sending them.
type signals struct{ sent []string }

// kill passes probes (signal 0) on to the system and records other signals.
func (s *signals) kill(pid int, sig syscall.Signal) error {
	if sig == 0 {
		return syscall.Kill(pid, sig)
	}
	s.sent = append(s.sent, fmt.Sprintf("%d %v", pid, sig))
	return nil
}

// fakeGroupID is above any real process ID, so registry entries with it are
// only the ones a test creates.
const fakeGroupID = 1 << 30

func TestRegistryKeepsGenerationsOfOneGroupIDApart(t *testing.T) {
	var sent signals
	group := func() *Group { return &Group{pgid: fakeGroupID, kill: sent.kill} }
	old := group()
	register(old)
	reused := group() // the ID now leads another group
	register(reused)
	defer unregister(reused)
	unregister(old) // cleanup of the old generation runs late
	if _, err := old.stop(); err != nil || len(sent.sent) != 0 {
		t.Fatalf("displaced generation: signals %v, %v", sent.sent, err)
	}
	registry.Lock()
	current := registry.groups[fakeGroupID]
	registry.Unlock()
	if current != reused {
		t.Fatal("old cleanup removed the new generation")
	}
	if _, err := reused.stop(); err != nil || !slices.Equal(sent.sent, []string{fmt.Sprintf("%d killed", -fakeGroupID)}) {
		t.Fatalf("live generation: signals %v, %v", sent.sent, err)
	}
	waitGone(t, fakeGroupID, 0, func(int, syscall.Signal) error { return syscall.ESRCH })
	if _, err := reused.stop(); err != nil || len(sent.sent) != 1 {
		t.Fatalf("generation seen gone: signals %v, %v", sent.sent, err)
	}
}

func TestWaitGoneProbesUnderTheSignalLock(t *testing.T) {
	var sent signals
	g := &Group{pgid: fakeGroupID, kill: sent.kill}
	register(g)
	defer unregister(g)
	// Appended only under the registry lock: by probes and by stop's signal.
	var events []string
	g.kill = func(pid int, sig syscall.Signal) error {
		events = append(events, fmt.Sprintf("signal %v", sig))
		return sent.kill(pid, sig)
	}
	stopped := make(chan struct{})
	// The first probe starts stop while it holds the lock, so stop waits
	// for the lock and can only finish between two probes. A probe sees the
	// signal under the same lock that stop holds while it signals.
	waitGone(t, fakeGroupID, 10*time.Second, func(int, syscall.Signal) error {
		if registry.TryLock() {
			registry.Unlock()
			t.Error("probe ran without the registry lock")
		}
		if len(sent.sent) > 0 {
			events = append(events, "probe gone")
			return syscall.ESRCH
		}
		if len(events) == 0 {
			go func() {
				defer close(stopped)
				if _, err := g.stop(); err != nil {
					t.Error(err)
				}
			}()
		}
		events = append(events, "probe present")
		return nil
	})
	<-stopped
	want := []string{"probe present", "signal killed", "probe gone"}
	if got := slices.Compact(slices.Clone(events)); !slices.Equal(got, want) || !g.isGone() {
		t.Fatalf("events %v, want %v; gone %v", events, want, g.isGone())
	}
	if _, err := g.stop(); err != nil || len(sent.sent) != 1 {
		t.Fatalf("signal after the group was seen gone: %v, %v", sent.sent, err)
	}
}

func TestCleanupWaitEndsWhenAnotherGenerationTakesTheID(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var sent signals
		old := &Group{pgid: fakeGroupID, kill: func(int, syscall.Signal) error { return nil }}
		register(old)
		defer unregister(old)
		reused := &Group{pgid: fakeGroupID, kill: sent.kill}
		defer unregister(reused)
		go func() {
			time.Sleep(10 * time.Millisecond)
			register(reused) // the ID now leads a live group
		}()
		waitGroupGone(t, old, 25*time.Millisecond)
		if !old.isGone() || len(sent.sent) != 0 {
			t.Fatalf("gone %v, signals %v", old.isGone(), sent.sent)
		}
	})
}

func TestStartRejectsStdioThatIsNotAFile(t *testing.T) {
	for _, tc := range []struct {
		field string
		set   func(*exec.Cmd)
	}{
		{"Stdin", func(c *exec.Cmd) { c.Stdin = strings.NewReader("input") }},
		{"Stdout", func(c *exec.Cmd) { c.Stdout = new(bytes.Buffer) }},
		{"Stderr", func(c *exec.Cmd) { c.Stderr = new(bytes.Buffer) }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			cmd := exec.Command("true")
			tc.set(cmd)
			message, failed := testsupport.CatchFatal(t, func(t testing.TB) { Start(t, cmd) })
			if !failed || !strings.Contains(message, "cmd."+tc.field) || !strings.Contains(message, "t.TempDir()") || !strings.Contains(message, "os.Pipe") {
				t.Errorf("failed %v: unclear rejection %q", failed, message)
			}
			if cmd.Process != nil {
				t.Error("started the process")
			}
		})
	}
}

func TestExitedWithBlockedStdin(t *testing.T) {
	stdin, held, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer held.Close() // the test keeps the input open past the exit
	cmd := exec.Command("true")
	cmd.Stdin = stdin
	g := Start(t, cmd)
	wait.Until(t, "leader to exit", 10*time.Second, func() (bool, string) {
		return g.Exited(), fmt.Sprintf("exited=%v", g.Exited())
	})
	if code := g.Wait(0).ExitCode(); code != 0 {
		t.Fatalf("exit code %d", code)
	}
}

func TestOwnPipeReadableAfterWait(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	cmd := exec.Command("printf", "ready")
	cmd.Stdout = w
	g := Start(t, cmd)
	w.Close()
	g.Wait(10 * time.Second)
	if got, err := io.ReadAll(r); err != nil || string(got) != "ready" {
		t.Fatalf("read %q, %v after Wait", got, err)
	}
}

func TestCmdPipesWorkWhileLeaderRuns(t *testing.T) {
	cmd := exec.Command("cat")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := stdout.(*os.File).SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	g := Start(t, cmd)
	if _, err := io.WriteString(stdin, "ready\n"); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("read %q, %v", line, err)
	}
	stdin.Close()
	g.Wait(10 * time.Second)
}

func TestStartWaitsForCmdOnce(t *testing.T) {
	cmd := exec.Command("true")
	var state *os.ProcessState
	t.Run("leader", func(t *testing.T) {
		state = Start(t, cmd).Wait(10 * time.Second)
		if cmd.ProcessState == nil || cmd.ProcessState != state {
			t.Errorf("cmd.ProcessState %v, Wait returned %v", cmd.ProcessState, state)
		}
	})
	if err := cmd.Wait(); err == nil || !strings.Contains(err.Error(), "Wait was already called") {
		t.Fatalf("cmd.Wait after cleanup: %v", err)
	}
	if cmd.ProcessState != state {
		t.Fatalf("cmd.ProcessState changed after cleanup: %v", cmd.ProcessState)
	}
}

func TestStartRejectsCommandWithCancel(t *testing.T) {
	for name, cmd := range map[string]*exec.Cmd{
		"CommandContext": exec.CommandContext(t.Context(), "true"),
		"custom Cancel": func() *exec.Cmd {
			cmd := exec.CommandContext(t.Context(), "true")
			cmd.Cancel = func() error { return nil }
			return cmd
		}(),
	} {
		t.Run(name, func(t *testing.T) {
			message, failed := testsupport.CatchFatal(t, func(t testing.TB) { Start(t, cmd) })
			if !failed || !strings.Contains(message, "cmd.Cancel") || !strings.Contains(message, "Wait(limit)") || !strings.Contains(message, "cleanup") {
				t.Errorf("failed %v: unclear rejection %q", failed, message)
			}
			if cmd.Process != nil {
				t.Error("started the process")
			}
		})
	}
}

func TestWaitLeavesFileOutputComplete(t *testing.T) {
	const size = 1 << 20
	path := filepath.Join(t.TempDir(), "out")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	cmd := exec.Command("head", "-c", strconv.Itoa(size), "/dev/zero")
	cmd.Stdout = out
	Start(t, cmd).Wait(10 * time.Second)
	if info, err := os.Stat(path); err != nil || info.Size() != size {
		t.Fatalf("output %v, %v; want %d bytes", info, err, size)
	}
}

func TestCleanupReportsSignalOutcomeWhenWaitBlocks(t *testing.T) {
	for _, tc := range []struct {
		want string
		err  error
		gone bool
	}{
		{"SIGKILL sent", nil, false},
		{"SIGKILL failed: " + syscall.EPERM.Error() + " (EPERM)", syscall.EPERM, false},
		{"SIGKILL failed: " + syscall.ESRCH.Error() + " (ESRCH, group already gone)", syscall.ESRCH, false},
		{"SIGKILL failed: " + syscall.EIO.Error(), syscall.EIO, false},
		{"SIGKILL skipped: group already gone", nil, true},
	} {
		t.Run(tc.want, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r := &testsupport.Recorder{T: t}
				calls := 0
				g := &Group{t: r, pgid: 42, gone: tc.gone, exited: make(chan struct{}), kill: func(pid int, sig syscall.Signal) error {
					calls++
					if pid != -42 || sig != syscall.SIGKILL {
						t.Fatalf("signal %d to %d", sig, pid)
					}
					return tc.err
				}}
				g.cleanup()
				_, reported := r.Finish()
				last := reported[len(reported)-1]
				for _, part := range []string{"42", "10s", "cmd.Wait has not returned", tc.want} {
					if !strings.Contains(last, part) {
						t.Errorf("missing %q in %q", part, last)
					}
				}
				if tc.gone && calls != 0 || !tc.gone && calls != 1 {
					t.Errorf("kill calls = %d", calls)
				}
			})
		})
	}
}

func TestContextWaitDelayKillsLeaderBeforeCleanup(t *testing.T) {
	var pgid int
	t.Run("leader", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ready := filepath.Join(t.TempDir(), "ready")
		cmd := exec.CommandContext(ctx, "sh", "-c", `sleep 120 & echo ready > "$1.new" && mv "$1.new" "$1" && wait`, "sh", ready)
		cmd.Cancel = nil
		cmd.WaitDelay = time.Millisecond
		g := Start(t, cmd)
		pgid = cmd.Process.Pid
		wait.File(t, ready, 10*time.Second)
		cancel()
		if status := g.Wait(10 * time.Second).Sys().(syscall.WaitStatus); status.Signal() != syscall.SIGKILL {
			t.Fatalf("leader status %v", status)
		}
	})
	if err := syscall.Kill(-pgid, 0); err != syscall.ESRCH {
		t.Fatalf("group after cleanup: %v", err)
	}
}

func TestCleanupToleratesPermissionErrorForReapedGroup(t *testing.T) {
	exited := make(chan struct{})
	close(exited)
	var signals []syscall.Signal
	g := &Group{t: t, pgid: fakeGroupID, exited: exited, kill: func(_ int, sig syscall.Signal) error {
		signals = append(signals, sig)
		if sig == syscall.SIGKILL {
			return syscall.EPERM
		}
		return syscall.ESRCH
	}}
	g.cleanup()
	if !slices.Equal(signals, []syscall.Signal{syscall.SIGKILL, 0}) {
		t.Fatal(signals)
	}
}

func TestCleanupOfReapedGroupReportsUnexpectedErrors(t *testing.T) {
	for _, tc := range []struct {
		name    string
		killErr error
		waitErr error
		want    []string
	}{
		{"kill error", syscall.EIO, nil, []string{fmt.Sprintf("kill group %d: %v", fakeGroupID, syscall.EIO)}},
		{"wait error", syscall.ESRCH, errors.New("copy output: broken"), []string{fmt.Sprintf("wait for group leader %d: copy output: broken", fakeGroupID)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &testsupport.Recorder{T: t}
			exited := make(chan struct{})
			close(exited)
			g := &Group{t: r, pgid: fakeGroupID, exited: exited, err: tc.waitErr, kill: func(_ int, sig syscall.Signal) error {
				if sig == syscall.SIGKILL {
					return tc.killErr
				}
				return syscall.ESRCH
			}}
			g.cleanup()
			if _, reported := r.Finish(); !slices.Equal(reported, tc.want) {
				t.Fatalf("errors %q, want %q", reported, tc.want)
			}
		})
	}
}

func TestWaitGoneFailsOnUnexpectedProbeError(t *testing.T) {
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) {
		waitGone(t, fakeGroupID, 10*time.Second, func(int, syscall.Signal) error { return syscall.EINVAL })
	})
	if want := fmt.Sprintf("probe process group %d: %v", fakeGroupID, syscall.EINVAL); !failed || message != want {
		t.Fatalf("failed %v: %q, want %q", failed, message, want)
	}
}

func TestWaitFailsWhenCmdWaitFails(t *testing.T) {
	// Wait on a command that never started fails without an exit status.
	g := &Group{pgid: fakeGroupID, exited: make(chan struct{})}
	g.reap(exec.Command("true"))
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) {
		g.t = t
		g.Wait(0)
	})
	if want := fmt.Sprintf("wait for group leader %d: exec: not started", fakeGroupID); !failed || message != want {
		t.Fatalf("failed %v: %q, want %q", failed, message, want)
	}
}

func TestStartFailsWhenCommandCannotStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing")
	cmd := exec.Command(path)
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) { Start(t, cmd) })
	if !failed || !strings.HasPrefix(message, "start process group: ") || !strings.Contains(message, path) || !strings.Contains(message, syscall.ENOENT.Error()) {
		t.Fatalf("failed %v: %q", failed, message)
	}
}

func TestStartKeepsCallerAttributesAndLeadsOwnGroup(t *testing.T) {
	stdin, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	defer release.Close()
	cred := &syscall.Credential{Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), NoSetGroups: true}
	cmd := exec.Command("cat")
	cmd.Stdin = stdin
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: cred, Pgid: syscall.Getpgrp()}
	g := Start(t, cmd)
	if cmd.SysProcAttr.Credential != cred {
		t.Errorf("credential %v, want the caller's %v", cmd.SysProcAttr.Credential, cred)
	}
	pid := cmd.Process.Pid
	if group, err := syscall.Getpgid(pid); err != nil || group != pid {
		t.Errorf("leader %d in group %d, %v; want its own group", pid, group, err)
	}
	release.Close()
	g.Wait(10 * time.Second)
}
