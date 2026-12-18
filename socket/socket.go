// Package socket allocates private directories for Unix-domain socket fixtures.
package socket

import (
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// macOS has a 104-byte sun_path including the trailing NUL.
const maxPath = 103

const nameLength = 6

// Dir creates an empty private directory with a short random name in
// os.TempDir and returns its absolute path with symlinks resolved. It fails
// the test if filepath.Join(dir, longest) does not fit in a Unix socket
// address (103 bytes on macOS), and says by how many bytes TMPDIR must be
// shortened. Pass the longest socket path, relative to dir, that the test
// or the program under test will create. Cleanup removes the directory.
func Dir(t testing.TB, longest string) string {
	t.Helper()
	abs, err := filepath.Abs(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	for {
		dir := filepath.Join(base, rand.Text()[:nameLength])
		if path := filepath.Join(dir, longest); len(path) > maxPath {
			t.Fatalf("socket path %s needs %d bytes, more than the %d-byte limit; shorten TMPDIR (%s) by %d bytes", path, len(path), maxPath, base, len(path)-maxPath)
		}
		err := os.Mkdir(dir, 0700)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := os.RemoveAll(dir); err != nil {
				t.Error(err)
			}
		})
		return dir
	}
}
