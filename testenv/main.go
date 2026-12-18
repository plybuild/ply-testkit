package testenv

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/plybuild/ply-testkit/internal/isolation"
)

// IsolateMain runs a test suite with a private home and temporary directory.
// Call from TestMain before starting goroutines, with m.Run or a callback
// that configures the suite and returns m.Run(). Initial setup requires go on
// PATH. A setup failure returns 1 before run is called.
//
// A reexecuted test binary must inherit the isolation environment to borrow the
// active directory. It then runs its own callback once. Handle helpers with a
// custom environment in TestMain before calling IsolateMain.
//
// Wait for children before returning. After run returns, the owner restores
// its environment and removes its directory. If a test panic, timeout or
// interruption terminates the process before cleanup, the directory remains.
// Later suites skip occupied directories.
func IsolateMain(run func() int) (code int) {
	env := environment{}
	defer func() {
		if err := env.restore(); err != nil {
			code = cleanupFailure(code, "environment", err)
		}
	}()
	if marker, ok := os.LookupEnv(isolation.Marker); ok {
		ceiling, err := isolation.Ceiling(marker)
		if err != nil {
			return setupFailure("invalid inherited isolation", err)
		}
		for key, value := range map[string]string{"GIT_CEILING_DIRECTORIES": ceiling, "GIT_CONFIG_NOSYSTEM": "1"} {
			if _, ok := os.LookupEnv(key); !ok {
				if err := env.set(key, value); err != nil {
					return setupFailure("restore "+key, err)
				}
			}
		}
		return run()
	}
	base := os.Getenv("TMPDIR")
	if base == "" {
		base = os.Getenv("GOTMPDIR")
	}
	if base == "" {
		base = os.TempDir()
	}
	abs, err := filepath.Abs(base)
	if err != nil {
		return setupFailure("resolve "+base, err)
	}
	base, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return setupFailure("resolve "+abs, err)
	}
	if strings.ContainsRune(base, os.PathListSeparator) {
		return setupFailure("select temporary directory", fmt.Errorf("cannot represent Git discovery ceiling %s", base))
	}
	root, err := shortRoot(base)
	if err != nil {
		return setupFailure("create test directory", err)
	}
	defer func() {
		if err := removeRoot(root); err != nil {
			code = cleanupFailure(code, root, err)
		}
	}()
	if err := configure(root, base, env.set, true); err != nil {
		return setupFailure("configure "+root, err)
	}
	release := isolation.OwnSuiteRoot(root)
	defer release()
	return run()
}

func setupFailure(op string, err error) int {
	fmt.Fprintf(os.Stderr, "testenv.IsolateMain: %s: %v\n", op, err)
	return 1
}

func cleanupFailure(code int, path string, err error) int {
	fmt.Fprintf(os.Stderr, "testenv.IsolateMain: cleanup %s: %v\n", path, err)
	if code == 0 {
		return 1
	}
	return code
}

type originalValue struct {
	value   string
	present bool
}

type environment map[string]originalValue

func (e environment) set(key, value string) error {
	if _, saved := e[key]; !saved {
		old, ok := os.LookupEnv(key)
		e[key] = originalValue{old, ok}
	}
	return os.Setenv(key, value)
}

func (e environment) restore() error {
	var errs []error
	for key, old := range e {
		var err error
		if old.present {
			err = os.Setenv(key, old.value)
		} else {
			err = os.Unsetenv(key)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func shortRoot(base string) (string, error) {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	// Increment the name as a base-36 counter, starting with all names of
	// length one. A successful mkdir is the sole claim of ownership.
	digits := []int{0}
	for {
		name := make([]byte, len(digits))
		for i, d := range digits {
			name[i] = alphabet[d]
		}
		path := filepath.Join(base, string(name))
		err := os.Mkdir(path, 0700)
		if err == nil {
			return path, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		i := len(digits) - 1
		for i >= 0 && digits[i] == len(alphabet)-1 {
			digits[i] = 0
			i--
		}
		if i < 0 {
			digits = append(digits, 0)
		} else {
			digits[i]++
		}
	}
}
