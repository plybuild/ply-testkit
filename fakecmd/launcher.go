package fakecmd

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/plybuild/ply-testkit/internal/isolation"
)

const launcherMode = 0700

var launchers = struct {
	sync.Mutex
	live map[string][]string
}{live: make(map[string][]string)}

func writeLauncher(t testing.TB, path, script string) error {
	launchers.Lock()
	defer launchers.Unlock()
	if root := isolation.SuiteRoot(); root != "" {
		return writeSuiteLauncher(root, path, script)
	}

	// Without a suite root, every source belongs to a living fixture.
	var linked bool
	// Prefer the latest source, which may have replaced a modified one.
	for _, source := range slices.Backward(launchers.live[script]) {
		if launcherMatches(source, script) && os.Link(source, path) == nil {
			linked = true
			break
		}
	}
	if !linked {
		if err := os.WriteFile(path, []byte(script), launcherMode); err != nil {
			return err
		}
	}
	launchers.live[script] = append(launchers.live[script], path)
	t.Cleanup(func() {
		// This runs before the fixture's TempDir cleanup.
		launchers.Lock()
		defer launchers.Unlock()
		paths := slices.DeleteFunc(launchers.live[script], func(p string) bool { return p == path })
		if len(paths) == 0 {
			delete(launchers.live, script)
		} else {
			launchers.live[script] = paths
		}
	})
	return nil
}

func writeSuiteLauncher(root, path, script string) error {
	source := filepath.Join(root, fmt.Sprintf(".fakecmd-%x", sha256.Sum256([]byte(script))))
	if !launcherMatches(source, script) {
		if err := replaceSuiteLauncher(source, script); err != nil {
			return err
		}
	}
	if err := os.Link(source, path); err == nil {
		return nil
	}
	return os.WriteFile(path, []byte(script), launcherMode)
}

func launcherMatches(path, script string) bool {
	info, err := os.Lstat(path)
	if err != nil || info.Mode() != launcherMode {
		return false
	}
	data, err := os.ReadFile(path)
	return err == nil && string(data) == script
}

// Replace the directory entry so existing hard links keep their own inode.
func replaceSuiteLauncher(path, script string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".fakecmd-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(script)
	if err == nil {
		err = file.Chmod(launcherMode)
	}
	closed := file.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	return os.Rename(file.Name(), path)
}
