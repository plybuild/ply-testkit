//go:build unix

package socket

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plybuild/ply-testkit/internal/testsupport"
)

// symlinkedTempDir points TMPDIR at a symlink, in a directory of its own, to
// the physical form of the caller's TMPDIR, and GOTMPDIR at another
// directory, and returns that physical TMPDIR. Dir then needs no more room
// than with the caller's TMPDIR.
func symlinkedTempDir(t *testing.T) string {
	t.Helper()
	physical := testsupport.PhysicalPath(t, os.TempDir())
	link := filepath.Join(t.TempDir(), "l")
	if err := os.Symlink(physical, link); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	t.Setenv("TMPDIR", link)
	t.Setenv("GOTMPDIR", other)
	return physical
}

func TestDirFitsLongestSocket(t *testing.T) {
	const longest = "s/service/state/sock"
	physical := symlinkedTempDir(t)
	var dir string
	t.Run("listener", func(t *testing.T) {
		dir = Dir(t, longest)
		if !filepath.IsAbs(dir) {
			t.Fatalf("relative directory %q", dir)
		}
		if resolved, err := filepath.EvalSymlinks(dir); err != nil || resolved != dir {
			t.Fatalf("directory %q resolves to %q, %v", dir, resolved, err)
		}
		if parent := filepath.Dir(dir); parent != physical {
			t.Fatalf("directory %q is in %q, want the physical TMPDIR %q", dir, parent, physical)
		}
		info, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if mode := info.Mode().Perm(); mode != 0700 {
			t.Fatalf("directory %q has mode %v, want %v", dir, mode, os.FileMode(0700))
		}
		path := filepath.Join(dir, longest)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		l, err := net.Listen("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		defer l.Close()
		c, err := net.Dial("unix", path)
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	})
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("socket directory survived cleanup: %v", err)
	}
}

func TestDirRejectsLayoutBeyondLimit(t *testing.T) {
	base := testsupport.PhysicalPath(t, t.TempDir())
	long := filepath.Join(base, strings.Repeat("d", 90))
	if err := os.Mkdir(long, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)
	const longest = "s/service/state/sock"
	message, failed := testsupport.CatchFatal(t, func(t testing.TB) { Dir(t, longest) })
	need := len(long) + len("/xxxxxx/") + len(longest)
	if !failed || !strings.Contains(message, fmt.Sprintf("%d bytes", need)) || !strings.Contains(message, fmt.Sprintf("by %d bytes", need-103)) {
		t.Fatalf("failed %v: %q", failed, message)
	}
	entries, err := os.ReadDir(long)
	if err != nil || len(entries) != 0 {
		t.Fatalf("left %v behind: %v", entries, err)
	}
}

func TestDirGivesDistinctDirectories(t *testing.T) {
	if first, second := Dir(t, "s"), Dir(t, "s"); first == second {
		t.Fatalf("shared directory %q", first)
	}
}
