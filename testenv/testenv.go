// Package testenv isolates a test and the commands it starts from the
// caller's temporary directories, Git environment and home directory.
package testenv

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plybuild/ply-testkit/internal/isolation"
)

// Isolate sets TMPDIR and GOTMPDIR to a private physical directory. Its parent
// is Git's discovery ceiling. The test gets a fresh HOME and Git environment.
// Create repositories and scratch files beneath the returned root.
// Call before t.TempDir in a non-parallel test. Cleanup restores the
// environment and removes the isolated directory.
func Isolate(t testing.TB) string {
	t.Helper()
	base := os.Getenv("GOTMPDIR")
	dir, err := os.MkdirTemp(base, "testenv-")
	if err != nil {
		t.Fatal(err)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	cleanupPath := abs
	t.Cleanup(func() {
		if err := removeRoot(cleanupPath); err != nil {
			t.Error(err)
		}
	})
	root, err := filepath.EvalSymlinks(abs)
	if err != nil {
		t.Fatal(err)
	}
	cleanupPath = root
	set := func(key, value string) error {
		t.Setenv(key, value)
		return nil
	}
	_, suite := os.LookupEnv(isolation.Marker)
	if err := configure(root, filepath.Dir(root), set, suite); err != nil {
		t.Fatal(err)
	}
	return root
}

type setter func(string, string) error

func configure(root, ceiling string, set setter, mark bool) error {
	home := filepath.Join(root, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		return err
	}
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(key, "GIT_") {
			if err := set(key, ""); err != nil {
				return err
			}
			if err := os.Unsetenv(key); err != nil {
				return err
			}
		}
	}
	if err := pinGoEnvironment(set); err != nil {
		return err
	}
	for key, rel := range map[string]string{
		"XDG_CONFIG_HOME": ".config",
		"XDG_STATE_HOME":  ".local/state",
		"XDG_CACHE_HOME":  ".cache",
		"XDG_DATA_HOME":   ".local/share",
	} {
		path := filepath.Join(home, rel)
		if err := os.MkdirAll(path, 0700); err != nil {
			return err
		}
		if err := set(key, path); err != nil {
			return err
		}
	}
	for key, value := range map[string]string{
		"HOME":                    home,
		"GIT_CONFIG_NOSYSTEM":     "1",
		"TMPDIR":                  root,
		"GOTMPDIR":                root,
		"GIT_CEILING_DIRECTORIES": ceiling,
	} {
		if err := set(key, value); err != nil {
			return err
		}
	}
	// A telemetry sidecar can keep writing into the new home after a Go
	// command returns. Configure only this fixture before starting commands.
	cmd := exec.Command("go", "telemetry", "off")
	cmd.Dir = home
	cmd.Env = []string{
		"HOME=" + home, "XDG_CONFIG_HOME=" + os.Getenv("XDG_CONFIG_HOME"),
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + root,
		"GOTOOLCHAIN=local", "GOENV=off",
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("disable telemetry in test home: %w: %s", err, out)
	}
	if mark {
		value, err := isolation.Mark(root, ceiling)
		if err != nil {
			return fmt.Errorf("write isolation marker: %w", err)
		}
		return set(isolation.Marker, value)
	}
	return nil
}

// Read effective values before changing HOME or XDG_CONFIG_HOME, including
// settings persisted with go env -w and platform-specific cache defaults.
func pinGoEnvironment(set setter) error {
	var missing []string
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		if os.Getenv(key) == "" {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	args := append([]string{"env", "-json"}, missing...)
	cmd := exec.Command("go", args...)
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	data, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("read Go environment: %w", err)
	}
	var values map[string]string
	if err := json.Unmarshal(data, &values); err != nil {
		return fmt.Errorf("decode Go environment: %w", err)
	}
	for _, key := range missing {
		value, ok := values[key]
		if !ok {
			return fmt.Errorf("go env omitted %s", key)
		}
		if err := set(key, value); err != nil {
			return err
		}
	}
	return nil
}

func removeRoot(root string) error {
	err := os.RemoveAll(root)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	// Module caches can contain read-only directories. WalkDir visits each
	// directory before reading its children and leaves symlinks alone.
	err = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.Chmod(path, 0700)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(root)
}
