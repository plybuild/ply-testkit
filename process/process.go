//go:build unix

// Package process manages the lifetime of Unix subprocesses used in tests.
package process

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/wait"
)

// Group is a process group started by Start. Its methods must be called
// from the test goroutine.
type Group struct {
	t    testing.TB
	pgid int
	kill func(pid int, sig syscall.Signal) error

	exited chan struct{} // closed when the leader is reaped
	state  *os.ProcessState
	err    error

	gone  bool // WaitGone saw the group disappear; guarded by registry
	watch *groupWatch
}

type groupWatch struct {
	pid      int
	lifetime *os.File
	exited   chan struct{}
	retired  bool
}

// registry maps the process group ID of each Group to the Group until its
// cleanup. Its lock orders WaitGone's marking against cleanup's signal.
var registry = struct {
	sync.Mutex
	groups map[int]*Group
}{groups: map[int]*Group{}}

// Start runs cmd as leader of a new process group and returns the group.
// The library calls cmd.Wait once, as soon as the leader exits. Test
// cleanup kills the group with SIGKILL and waits until the group is gone
// (WaitGone). Callers must not call cmd.Wait. They may signal cmd.Process.
//
// Use exec.Command for a process whose lifetime is managed by the test.
// Start rejects a non-nil cmd.Cancel. With exec.CommandContext, a nil Cancel
// and a nonzero WaitDelay, os/exec can still kill the leader after the
// context is done and the delay expires. Wait(limit) bounds the test's wait.
// Start still reaps the leader and cleans up the group at test cleanup.
//
// cmd.Stdin, cmd.Stdout and cmd.Stderr must be nil or an *os.File, such as
// a file created in t.TempDir() or an end of os.Pipe. Start fails the test
// for any other type. Pipes from cmd.StdinPipe, StdoutPipe and StderrPipe
// work while the leader runs and close when it is reaped, as with
// cmd.Wait. To read output after the leader exits, use a file or your own
// end of os.Pipe.
//
// On macOS, the group is also killed if the test binary exits without
// running cleanup. Descendants must stay in the group. A descendant that
// leaves it with setsid is not detected, even when it keeps a pipe open. On Linux,
// orphaned children need a reaping init process. Once the leader is reaped
// and the last member has exited, the system may reuse the group ID.
// Cleanup skips the kill when WaitGone has already seen the group
// disappear; otherwise a reused ID would need the process ID counter to
// wrap between the group emptying and cleanup.
func Start(t testing.TB, cmd *exec.Cmd) *Group {
	t.Helper()
	for _, stdio := range []struct {
		field string
		value any
	}{{"Stdin", cmd.Stdin}, {"Stdout", cmd.Stdout}, {"Stderr", cmd.Stderr}} {
		if _, file := stdio.value.(*os.File); stdio.value != nil && !file {
			t.Fatalf("process.Start: cmd.%s is %T; use nil, a file created in t.TempDir() or an end of os.Pipe", stdio.field, stdio.value)
		}
	}
	if cmd.Cancel != nil {
		t.Fatal("process.Start: cmd.Cancel is set, as by exec.CommandContext; Start owns stopping and cleanup, so create the command with exec.Command and bound the test with Wait(limit) and cleanup instead of a context")
	}
	attr := syscall.SysProcAttr{}
	if cmd.SysProcAttr != nil {
		attr = *cmd.SysProcAttr
	}
	attr.Setpgid = true
	attr.Pgid = 0
	cmd.SysProcAttr = &attr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start process group: %v", err)
	}
	g := &Group{t: t, pgid: cmd.Process.Pid, kill: syscall.Kill, exited: make(chan struct{})}
	watch, err := startGroupWatch(g.pgid)
	g.watch = watch
	register(g)
	go g.reap(cmd)
	t.Cleanup(g.cleanup)
	if err != nil {
		t.Fatalf("start watchdog for group %d: %v", g.pgid, err)
	}
	return g
}

func (g *Group) cleanup() {
	t := g.t
	defer unregister(g)
	outcome, err := g.stop()
	if err != nil && !errors.Is(err, syscall.ESRCH) && !errors.Is(err, syscall.EPERM) {
		t.Errorf("kill group %d: %v", g.pgid, err)
	}
	reaped := time.NewTimer(10 * time.Second)
	defer reaped.Stop()
	select {
	case <-g.exited:
	case <-reaped.C:
		t.Errorf("group leader %d not reaped within 10s: cmd.Wait has not returned. %s", g.pgid, outcome)
		return
	}
	if g.err != nil {
		t.Errorf("wait for group leader %d: %v", g.pgid, g.err)
	}
	if g.watch != nil {
		select {
		case <-g.watch.exited:
		case <-reaped.C:
			t.Errorf("group %d watchdog not reaped within 10s", g.pgid)
			return
		}
	}
	waitGroupGone(t, g, 10*time.Second)
}

// register records g. A Group it displaces is gone: its ID now leads
// another group, which the system allows only once the old group is empty.
func register(g *Group) {
	registry.Lock()
	defer registry.Unlock()
	if old := registry.groups[g.pgid]; old != nil {
		old.gone = true
	}
	registry.groups[g.pgid] = g
}

// unregister removes g but not a later Group with the same reused ID.
func unregister(g *Group) {
	registry.Lock()
	defer registry.Unlock()
	if registry.groups[g.pgid] == g {
		delete(registry.groups, g.pgid)
	}
}

func (g *Group) isGone() bool {
	registry.Lock()
	defer registry.Unlock()
	return g.gone
}

// stop kills the group unless WaitGone has seen it disappear.
func (g *Group) stop() (string, error) {
	registry.Lock()
	defer registry.Unlock()
	if g.watch != nil && g.watch.lifetime != nil {
		defer g.watch.closeLifetime()
	}
	if g.gone || (g.watch != nil && g.watch.retired) {
		return "SIGKILL skipped: group already gone", nil
	}
	if err := g.kill(-g.pgid, syscall.SIGKILL); err != nil {
		outcome := "SIGKILL failed: " + err.Error()
		switch {
		case errors.Is(err, syscall.EPERM):
			outcome += " (EPERM)"
		case errors.Is(err, syscall.ESRCH):
			outcome += " (ESRCH, group already gone)"
		}
		return outcome, err
	}
	return "SIGKILL sent", nil
}

func (w *groupWatch) closeLifetime() {
	_ = w.lifetime.Close()
	w.lifetime = nil
}

func (g *Group) retireWatch() error {
	w := g.watch
	if w == nil || w.lifetime == nil || !g.Exited() {
		return nil
	}
	alone, err := w.onlyMember(g.pgid)
	if err != nil || !alone {
		return err
	}
	if _, err := w.lifetime.WriteString("done\n"); err != nil {
		return err
	}
	w.retired = true
	w.closeLifetime()
	return nil
}

// reap is the only caller of cmd.Wait. With file stdio exec copies nothing,
// so Wait returns as soon as the leader is reaped.
func (g *Group) reap(cmd *exec.Cmd) {
	err := cmd.Wait()
	var exitErr *exec.ExitError
	if err != nil && !errors.As(err, &exitErr) {
		g.err = err
	}
	g.state = cmd.ProcessState
	close(g.exited)
	if g.watch != nil {
		registry.Lock()
		_ = g.retireWatch()
		registry.Unlock()
	}
}

// Wait returns the leader's state once cmd.Wait has returned, which it does
// when the leader is reaped. It fails the test if the leader has not exited
// within limit. Wait can be called repeatedly and returns the same state.
func (g *Group) Wait(limit time.Duration) *os.ProcessState {
	g.t.Helper()
	select {
	case <-g.exited:
	default:
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-g.exited:
		case <-timer.C:
			g.t.Fatalf("process group %d: leader still running after %s", g.pgid, limit)
			return nil
		}
	}
	if g.err != nil {
		g.t.Fatalf("wait for group leader %d: %v", g.pgid, g.err)
	}
	return g.state
}

// Exited reports without blocking whether the leader has exited and
// cmd.Wait has returned.
func (g *Group) Exited() bool {
	select {
	case <-g.exited:
		return true
	default:
		return false
	}
}

// waitGroupGone is cleanup's wait for g. It also ends when the registry
// marks g gone because another Group has taken its ID.
func waitGroupGone(t testing.TB, g *Group, limit time.Duration) {
	t.Helper()
	waitFor(t, g.pgid, limit, g.kill, g)
}

// WaitGone waits until no process remains in group pgid (kill(-pgid, 0)
// gives ESRCH). It sends no signal. EPERM counts as still present: on macOS
// a group with only zombies left gives EPERM. It fails the test after limit
// with the last probe result, and on any other error.
func WaitGone(t testing.TB, pgid int, limit time.Duration) {
	t.Helper()
	waitGone(t, pgid, limit, syscall.Kill)
}

func waitGone(t testing.TB, pgid int, limit time.Duration, kill func(pid int, sig syscall.Signal) error) {
	t.Helper()
	waitFor(t, pgid, limit, kill, nil)
}

// waitFor polls group pgid until it is gone or, when g is not nil, until g
// is marked gone.
func waitFor(t testing.TB, pgid int, limit time.Duration, kill func(pid int, sig syscall.Signal) error, g *Group) {
	t.Helper()
	var probe error
	seenGone := false
	wait.Until(t, fmt.Sprintf("process group %d to disappear", pgid), limit, func() (bool, string) {
		// Probe and mark under the lock of cleanup's signal decision, so no
		// signal goes to the ID between an observed ESRCH and the marking.
		registry.Lock()
		defer registry.Unlock()
		if g != nil && g.gone {
			seenGone = true
			return true, "group marked gone"
		}
		probe = kill(-pgid, 0)
		if registered := registry.groups[pgid]; registered != nil {
			if errors.Is(probe, syscall.ESRCH) {
				registered.gone = true
			} else if probe == nil && g == nil {
				if err := registered.retireWatch(); err != nil {
					probe = fmt.Errorf("retire watchdog: %w", err)
				}
			}
		}
		switch {
		case probe == nil:
			return false, "group still exists"
		case errors.Is(probe, syscall.EPERM):
			return false, "group still exists with no signalable member (EPERM)"
		default:
			return true, probe.Error()
		}
	})
	if !seenGone && !errors.Is(probe, syscall.ESRCH) {
		t.Fatalf("probe process group %d: %v", pgid, probe)
	}
}

// RejectReexec exits with an error when the first argument is one of the
// named application commands. Call it at the start of TestMain, before
// m.Run, in suites whose application code can execute its own binary.
func RejectReexec(commands ...string) {
	if len(os.Args) > 1 && slices.Contains(commands, os.Args[1]) {
		fmt.Fprintf(os.Stderr, "test binary refuses application command %q\n", os.Args[1])
		os.Exit(1)
	}
}
