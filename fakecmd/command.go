// Package fakecmd provides executable fixtures backed by the running test binary.
//
// Every call of a fixture runs the test binary. When GORACE is unset, the
// fixture sets GORACE=atexit_sleep_ms=0 for that call, so a test binary built
// with the race detector does not sleep for a second before the call exits.
package fakecmd

import (
	"bufio"
	"encoding/gob"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/plybuild/ply-testkit/internal/isolation"
)

// Reply is returned on every call. ExitCode is a Unix exit status (0 to 255).
type Reply struct {
	Stdout, Stderr []byte
	ExitCode       int
}

// Call records the arguments, physical working directory and process identity
// observed by the child before writing its reply.
type Call struct {
	Args []string // Empty, non-nil for a call without arguments.
	Dir  string
	PID  int
	PGID int
}

// Command is a private executable and its ordered call history.
type Command struct {
	t   testing.TB
	dir string
}

const dispatchFlag = "-fakecmd-dispatch"
const launcherPathFlag = "-launcher-path"

// New creates an executable for the lifetime of t. Call Dispatch at the start
// of TestMain. Wait for any children before the fixture is cleaned up.
func New(t testing.TB, reply Reply) *Command {
	t.Helper()
	if reply.ExitCode < 0 || reply.ExitCode > 255 {
		t.Fatalf("fakecmd.New: exit code %d outside 0..255", reply.ExitCode)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatalf("fakecmd.New: locate executable: %v", err)
	}
	dir, err := filepath.Abs(t.TempDir())
	if err != nil {
		t.Fatalf("fakecmd.New: resolve fixture: %v", err)
	}
	f := &Command{t: t, dir: dir}
	if err := os.Mkdir(filepath.Join(dir, "calls"), 0700); err != nil {
		t.Fatalf("fakecmd.New: create call log: %v", err)
	}
	if err := writeValue(filepath.Join(dir, "reply"), reply); err != nil {
		t.Fatalf("fakecmd.New: write reply: %v", err)
	}
	script := "#!/bin/sh\n"
	defaults := isolation.Defaults()
	// The coverage runtime writes a warning to stderr if its directory is missing.
	if dir, ok := os.LookupEnv("GOCOVERDIR"); ok {
		defaults = append(defaults, "GOCOVERDIR="+dir)
	}
	defaults = append(defaults, "GORACE=atexit_sleep_ms=0")
	for _, entry := range defaults {
		key, value, _ := strings.Cut(entry, "=")
		script += "if [ \"${" + key + "+x}\" != x ]; then export " + key + "=" + quote(value) + "; fi\n"
	}
	script += "exec " + quote(bin) + " " + dispatchFlag + " " + launcherPathFlag + " \"$0\" \"$@\"\n"
	if err := writeLauncher(t, f.Path(), script); err != nil {
		t.Fatalf("fakecmd.New: write launcher: %v", err)
	}
	return f
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// Path returns the absolute path to the executable.
// The file can be shared by other fixtures in the process. Do not modify it.
// Create a separate file to test a non-executable command.
// You can symlink to Path. Copying or hard-linking the executable to another
// directory breaks its association with the fixture.
func (f *Command) Path() string { return filepath.Join(f.dir, "command") }

// Calls returns a new snapshot in registration order.
func (f *Command) Calls() []Call {
	f.t.Helper()
	dir := filepath.Join(f.dir, "calls")
	log, err := lockLog(dir, syscall.LOCK_SH)
	if err != nil {
		f.t.Fatalf("fakecmd.Calls: %s: %v", dir, err)
	}
	names, err := log.Readdirnames(-1)
	log.Close() // published records are immutable
	slices.Sort(names)
	if err != nil {
		f.t.Fatalf("fakecmd.Calls: %s: %v", dir, err)
	}
	var calls []Call
	for i, name := range names {
		path := filepath.Join(dir, name)
		if name != recordName(i) {
			f.t.Fatalf("fakecmd.Calls: %s: unexpected record name", path)
		}
		call := Call{Args: []string{}}
		if err := readValue(path, &call); err != nil {
			f.t.Fatalf("fakecmd.Calls: %s: %v", path, err)
		}
		if call.PID <= 0 || call.PGID <= 0 || !filepath.IsAbs(call.Dir) {
			f.t.Fatalf("fakecmd.Calls: %s: incomplete process identity or directory", path)
		}
		calls = append(calls, call)
	}
	return calls
}

// Dispatch serves an explicit fixture invocation and exits with its status.
// All other invocations continue normally.
func Dispatch() {
	if len(os.Args) < 2 || os.Args[1] != dispatchFlag {
		return
	}
	code, err := dispatch(os.Args[2:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "fakecmd:", err)
		os.Exit(125)
	}
	os.Exit(code)
}

func dispatch(args []string) (int, error) {
	if len(args) < 2 || args[0] != launcherPathFlag || args[1] == "" {
		return 0, fmt.Errorf("expected %s followed by the launcher path", launcherPathFlag)
	}
	dir, err := launcherDir(args[1])
	if err != nil {
		return 0, fmt.Errorf("resolve launcher path: %w", err)
	}
	var reply Reply
	if err := readValue(filepath.Join(dir, "reply"), &reply); err != nil {
		return 0, fmt.Errorf("read reply: %w", err)
	}
	if reply.ExitCode < 0 || reply.ExitCode > 255 {
		return 0, fmt.Errorf("read reply: invalid exit code %d", reply.ExitCode)
	}
	cwd, err := os.Getwd()
	if err == nil {
		cwd, err = filepath.EvalSymlinks(cwd)
	}
	if err != nil {
		return 0, fmt.Errorf("resolve working directory: %w", err)
	}
	call := Call{Args: args[2:], Dir: cwd, PID: os.Getpid(), PGID: syscall.Getpgrp()}
	if err := record(dir, call); err != nil {
		return 0, fmt.Errorf("record call: %w", err)
	}
	if _, err := os.Stdout.Write(reply.Stdout); err != nil {
		return 0, fmt.Errorf("write stdout: %w", err)
	}
	if _, err := os.Stderr.Write(reply.Stderr); err != nil {
		return 0, fmt.Errorf("write stderr: %w", err)
	}
	return reply.ExitCode, nil
}

func launcherDir(path string) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		// Keep any ".." in the invocation path until symlinks are resolved.
		path = cwd + string(os.PathSeparator) + path
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	return filepath.Dir(path), nil
}

func recordName(index int) string { return fmt.Sprintf("%020d", index) }

// Closing the directory descriptor releases the lock even if the child dies.
// Only the final rename publishes a call. The next writer replaces any draft.
func record(dir string, call Call) error {
	log := filepath.Join(dir, "calls")
	d, err := lockLog(log, syscall.LOCK_EX)
	if err != nil {
		return err
	}
	defer d.Close()
	names, err := d.Readdirnames(-1)
	if err != nil {
		return err
	}
	pending := filepath.Join(dir, "pending")
	if err := writeValue(pending, call); err != nil {
		return err
	}
	return os.Rename(pending, filepath.Join(log, recordName(len(names))))
}

func lockLog(path string, mode int) (*os.File, error) {
	d, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(d.Fd()), mode); err != nil {
		d.Close()
		return nil, err
	}
	return d, nil
}

func writeValue(path string, value any) error {
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = gob.NewEncoder(file).Encode(value)
	closed := file.Close()
	if err != nil {
		return err
	}
	return closed
}

func readValue(path string, value any) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	reader := bufio.NewReader(file)
	dec := gob.NewDecoder(reader)
	if err := dec.Decode(value); err != nil {
		return err
	}
	if _, err := reader.Peek(1); err != io.EOF {
		if err != nil {
			return err
		}
		return fmt.Errorf("unexpected trailing data")
	}
	return nil
}
