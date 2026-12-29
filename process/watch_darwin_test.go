package process

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/internal/testsupport"
	"github.com/plybuild/ply-testkit/wait"
)

func TestGroupDisappearsAfterLeaderExitsWithoutWaitGone(t *testing.T) {
	cmd := exec.Command("true")
	Start(t, cmd).Wait(10 * time.Second)
	pgid := cmd.Process.Pid
	wait.Until(t, "process group to disappear after leader exits", 10*time.Second, func() (bool, string) {
		err := syscall.Kill(-pgid, 0)
		return errors.Is(err, syscall.ESRCH), fmt.Sprintf("probe group %d: %v", pgid, err)
	})
}

func TestGroupDiesWithTestBinary(t *testing.T) {
	peer := startProductGroup(t, "sleep", "120")
	for _, mode := range []string{"leader running", "leader reaped"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			cmd := testsupport.TestCommand(ctx, "TestStartGroupInTestBinary")
			cmd.Env = append(cmd.Env, "TEST_GROUP_MODE="+mode)
			stdout, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stderr = os.Stderr
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					_ = cmd.Process.Kill()
					_ = cmd.Wait()
				}
			}()
			var pgid int
			scanner := bufio.NewScanner(stdout)
			for scanner.Scan() {
				if _, err := fmt.Sscanf(scanner.Text(), "group ready: %d", &pgid); err == nil {
					break
				}
			}
			if pgid <= 0 {
				t.Fatalf("missing group ID: %v", scanner.Err())
			}
			t.Cleanup(func() {
				if t.Failed() {
					_ = syscall.Kill(-pgid, syscall.SIGKILL)
					WaitGone(t, pgid, 10*time.Second)
				}
			})
			if err := syscall.Kill(-pgid, 0); err != nil {
				t.Fatalf("group before killing test binary: %v", err)
			}
			if err := cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			var exit *exec.ExitError
			if err := cmd.Wait(); !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
				t.Fatalf("wait for test binary: %v", err)
			}
			WaitGone(t, pgid, 10*time.Second)
			if err := syscall.Kill(-peer.Process.Pid, 0); err != nil {
				t.Fatalf("separate group after test binary died: %v", err)
			}
		})
	}
}

func TestWatchdogIsReapedWhenGroupEnds(t *testing.T) {
	for _, ending := range []string{"cleanup", "WaitGone"} {
		t.Run(ending, func(t *testing.T) {
			var watchdogPID int
			t.Run("group", func(t *testing.T) {
				cmd := exec.Command("sleep", "120")
				if ending == "WaitGone" {
					cmd = exec.Command("true")
				}
				g := Start(t, cmd)
				watchdogPID = g.watch.pid
				if pgid, err := syscall.Getpgid(watchdogPID); err != nil || pgid != cmd.Process.Pid {
					t.Fatalf("watchdog group = %d, %v, want %d", pgid, err, cmd.Process.Pid)
				}
				if ending == "WaitGone" {
					g.Wait(10 * time.Second)
					WaitGone(t, cmd.Process.Pid, 10*time.Second)
					if err := syscall.Kill(watchdogPID, 0); err != syscall.ESRCH {
						t.Fatalf("watchdog after WaitGone: %v", err)
					}
				}
			})
			if err := syscall.Kill(watchdogPID, 0); err != syscall.ESRCH {
				t.Fatalf("watchdog after cleanup: %v", err)
			}
		})
	}
}

func TestStartGroupInTestBinary(t *testing.T) {
	mode := os.Getenv("TEST_GROUP_MODE")
	if mode == "" {
		t.Skip("helper test")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	cmd := exec.Command("sleep", "120")
	if mode == "leader reaped" {
		cmd = exec.Command("sh", "-c", `sleep 120 &`)
	}
	g := Start(t, cmd)
	if mode == "leader reaped" {
		g.Wait(10 * time.Second)
	}
	fmt.Printf("group ready: %d\n", cmd.Process.Pid)
	<-ctx.Done()
}
