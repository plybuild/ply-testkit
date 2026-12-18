//go:build unix

package socket

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fatalRecorder records the first fatal failure and stops only the goroutine
// that reported it.
type fatalRecorder struct {
	*testing.T
	message string
	failed  bool
}

func (r *fatalRecorder) Fatal(args ...any) { r.stop(fmt.Sprint(args...)) }

func (r *fatalRecorder) Fatalf(format string, args ...any) { r.stop(fmt.Sprintf(format, args...)) }

func (r *fatalRecorder) stop(message string) {
	r.failed, r.message = true, message
	runtime.Goexit()
}

func physicalTempDir(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDirFitsLongestSocket(t *testing.T) {
	const longest = "s/service/state/sock"
	var dir string
	t.Run("listener", func(t *testing.T) {
		dir = Dir(t, longest)
		if !filepath.IsAbs(dir) {
			t.Fatalf("relative directory %q", dir)
		}
		if resolved, err := filepath.EvalSymlinks(dir); err != nil || resolved != dir {
			t.Fatalf("directory %q resolves to %q, %v", dir, resolved, err)
		}
		if !strings.HasPrefix(dir, physicalTempDir(t)+string(os.PathSeparator)) {
			t.Fatalf("directory %q outside %q", dir, physicalTempDir(t))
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
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	long := filepath.Join(base, strings.Repeat("d", 90))
	if err := os.Mkdir(long, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", long)
	const longest = "s/service/state/sock"
	r := &fatalRecorder{T: t}
	done := make(chan struct{})
	go func() {
		defer close(done)
		Dir(r, longest)
	}()
	<-done
	need := len(long) + len("/xxxxxx/") + len(longest)
	if !r.failed || !strings.Contains(r.message, fmt.Sprintf("%d bytes", need)) || !strings.Contains(r.message, fmt.Sprintf("by %d bytes", need-103)) {
		t.Fatalf("failed %v: %q", r.failed, r.message)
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
