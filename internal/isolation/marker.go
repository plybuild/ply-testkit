// Package isolation shares the private suite marker with executable fixtures.
package isolation

import (
	"crypto/rand"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
)

const Marker = "TESTKIT_ISOLATION"

const markerFile = ".testkit-isolation"

var suiteRoot atomic.Pointer[string]

// OwnSuiteRoot publishes a root for the duration of a locally owned suite.
func OwnSuiteRoot(root string) func() {
	previous := suiteRoot.Swap(&root)
	return func() { suiteRoot.Store(previous) }
}

// SuiteRoot returns the locally owned root, or an empty string. An inherited
// marker alone does not give this process a root it can use for suite files.
func SuiteRoot() string {
	if root := suiteRoot.Load(); root != nil {
		return *root
	}
	return ""
}

// Mark pairs an inherited token with a live, owned directory. Keep the active
// Git ceiling in the directory since a child may override its environment.
func Mark(root, ceiling string) (string, error) {
	token := rand.Text()
	if err := os.WriteFile(filepath.Join(root, markerFile), []byte(token+"\n"+ceiling), 0600); err != nil {
		return "", err
	}
	return token + ":" + root, nil
}

func Ceiling(value string) (string, error) {
	token, root, ok := strings.Cut(value, ":")
	if !ok || token == "" || !filepath.IsAbs(root) {
		return "", fmt.Errorf("malformed marker")
	}
	path := filepath.Join(root, markerFile)
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("invalid marker file in %s", root)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	stored, ceiling, ok := strings.Cut(string(b), "\n")
	if !ok || stored != token || !filepath.IsAbs(ceiling) {
		return "", fmt.Errorf("marker mismatch in %s", root)
	}
	return ceiling, nil
}

// Defaults supplies only isolation settings to a fixture that may be started
// with an empty environment. The launcher keeps explicitly supplied values.
func Defaults() []string {
	if _, ok := os.LookupEnv(Marker); !ok {
		return nil
	}
	var env []string
	for _, key := range []string{Marker, "TMPDIR", "GOTMPDIR", "HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "GOENV", "GOPATH", "GOMODCACHE", "GOCACHE"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
