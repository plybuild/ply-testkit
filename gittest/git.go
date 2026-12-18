// Package gittest runs Git commands in isolated test fixtures.
package gittest

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const defaultDate = "2000-01-01T00:00:00Z"

// Command prepares an unstarted Git command in the existing directory dir.
// Git can discover a repository in dir. To work below its root, pass the
// root as dir and use Git's -C option. The command uses LC_ALL=C for English
// Git diagnostics. The caller runs and waits for cmd.
func Command(t testing.TB, dir string, args ...string) *exec.Cmd {
	t.Helper()
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatalf("gittest.Command: resolve %s: %v", dir, err)
	}
	dir, err = filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatalf("gittest.Command: resolve %s: %v", abs, err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatalf("gittest.Command: stat %s: %v", dir, err)
	}
	if !info.IsDir() {
		t.Fatalf("gittest.Command: open %s: not a directory", dir)
	}
	ceiling := filepath.Dir(dir)
	if strings.ContainsRune(ceiling, os.PathListSeparator) {
		t.Fatalf("gittest.Command: cannot represent Git discovery ceiling %s", ceiling)
	}
	base := os.Getenv("GOTMPDIR")
	if base == "" {
		base = os.TempDir()
	}
	absBase, err := filepath.Abs(base)
	if err != nil {
		t.Fatalf("gittest.Command: resolve temporary directory %s: %v", base, err)
	}
	home, err := os.MkdirTemp(absBase, "gittest-")
	if err != nil {
		t.Fatalf("gittest.Command: create private home in %s: %v", absBase, err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Errorf("gittest.Command: remove private home %s: %v", home, err)
		}
	})

	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	for _, entry := range cmd.Environ() {
		if !strings.HasPrefix(entry, "GIT_") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env,
		"HOME="+home,
		"LC_ALL=C",
		"XDG_CONFIG_HOME="+home,
		"GIT_CONFIG_GLOBAL="+os.DevNull,
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_ATTR_NOSYSTEM=1",
		"GIT_TEMPLATE_DIR="+home,
		"GIT_CEILING_DIRECTORIES="+ceiling,
		"GIT_AUTHOR_NAME=Test",
		"GIT_AUTHOR_EMAIL=test@example.invalid",
		"GIT_COMMITTER_NAME=Test",
		"GIT_COMMITTER_EMAIL=test@example.invalid",
		"GIT_AUTHOR_DATE="+defaultDate,
		"GIT_COMMITTER_DATE="+defaultDate,
	)
	return cmd
}

// Run runs Git and returns standard output with surrounding whitespace trimmed.
func Run(t testing.TB, dir string, args ...string) string {
	t.Helper()
	return run(t, "Run", Command(t, dir, args...))
}

// Init initializes a quiet, empty repository in dir with the given initial branch.
// It uses an empty Git template. Fixtures that use .git/info or .git/hooks
// must create those directories themselves.
func Init(t testing.TB, dir, branch string) {
	t.Helper()
	run(t, "Init", Command(t, dir, "init", "-q", "--initial-branch="+branch))
}

// Commit passes args to git commit and returns the full object ID of HEAD.
// A zero time selects midnight UTC on January 1, 2000. A nonzero time sets
// the default author and committer dates, retaining the supplied offset.
func Commit(t testing.TB, dir string, at time.Time, args ...string) string {
	t.Helper()
	cmd := Command(t, dir, append([]string{"commit"}, args...)...)
	if !at.IsZero() {
		date := at.Format(time.RFC3339)
		cmd.Env = append(cmd.Env, "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	}
	run(t, "Commit", cmd)
	return run(t, "Commit", Command(t, dir, "rev-parse", "--verify", "HEAD"))
}

func run(t testing.TB, helper string, cmd *exec.Cmd) string {
	t.Helper()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("gittest.%s: git %q in %s: %v\n%s%s", helper, cmd.Args[1:], cmd.Dir, err, stderr.Bytes(), out)
	}
	return strings.TrimSpace(string(out))
}
