package testsupport

import (
	"path/filepath"
	"testing"
)

// PhysicalPath returns an absolute path with symlinks resolved.
func PhysicalPath(t testing.TB, path string) string {
	t.Helper()
	abs, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	return physical
}
