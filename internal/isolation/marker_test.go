package isolation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plybuild/ply-testkit/internal/testsupport"
)

func TestCeilingReturnsTheCeilingStoredWithTheToken(t *testing.T) {
	root := testsupport.PhysicalPath(t, t.TempDir())
	const ceiling = "/ceiling with: colon"
	value, err := Mark(root, ceiling)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(value, ":"+root) {
		t.Fatalf("marker %q does not end with :%s", value, root)
	}
	got, err := Ceiling(value)
	if err != nil || got != ceiling {
		t.Fatalf("Ceiling(%q) = %q, %v; want %q", value, got, err, ceiling)
	}
}

func TestCeilingRejectsMarkersThatDoNotMatchALiveRoot(t *testing.T) {
	writeMarker := func(t *testing.T, dir, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, markerFile), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		// prepare returns the marker value for a fresh directory.
		prepare func(t *testing.T, dir string) string
		want    string
	}{
		{"no separator", func(t *testing.T, dir string) string { return "token" }, "malformed marker"},
		{"empty token", func(t *testing.T, dir string) string {
			writeMarker(t, dir, "\n/ceiling")
			return ":" + dir
		}, "malformed marker"},
		{"relative root", func(t *testing.T, dir string) string {
			writeMarker(t, dir, "token\n/ceiling")
			t.Chdir(filepath.Dir(dir))
			return "token:" + filepath.Base(dir)
		}, "malformed marker"},
		{"missing marker file", func(t *testing.T, dir string) string { return "token:" + dir }, "no such file"},
		{"marker file is a symlink", func(t *testing.T, dir string) string {
			target := filepath.Join(dir, "target")
			if err := os.WriteFile(target, []byte("token\n/ceiling"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, filepath.Join(dir, markerFile)); err != nil {
				t.Fatal(err)
			}
			return "token:" + dir
		}, "invalid marker file"},
		{"marker file is a directory", func(t *testing.T, dir string) string {
			if err := os.Mkdir(filepath.Join(dir, markerFile), 0700); err != nil {
				t.Fatal(err)
			}
			return "token:" + dir
		}, "invalid marker file"},
		{"other token", func(t *testing.T, dir string) string {
			writeMarker(t, dir, "other\n/ceiling")
			return "token:" + dir
		}, "marker mismatch"},
		{"no ceiling line", func(t *testing.T, dir string) string {
			writeMarker(t, dir, "token")
			return "token:" + dir
		}, "marker mismatch"},
		{"relative ceiling", func(t *testing.T, dir string) string {
			writeMarker(t, dir, "token\nceiling")
			return "token:" + dir
		}, "marker mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			value := tc.prepare(t, testsupport.PhysicalPath(t, t.TempDir()))
			got, err := Ceiling(value)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Ceiling(%q) = %q, %v; want an error containing %q", value, got, err, tc.want)
			}
		})
	}
}
