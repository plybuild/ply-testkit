package testenv

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/fakecmd"
	"github.com/plybuild/ply-testkit/internal/isolation"
	"github.com/plybuild/ply-testkit/internal/testsupport"
	"github.com/plybuild/ply-testkit/process"
	"github.com/plybuild/ply-testkit/socket"
)

func TestMain(m *testing.M) {
	mode := os.Getenv("SUITE_PROBE")
	if mode == "before" {
		fakecmd.Dispatch()
		process.RejectReexec("serve")
	}
	// With a cleared environment a fixture must still enter the wrapper.
	if mode == "" && (len(os.Args) == 1 || strings.HasPrefix(os.Args[1], "-test.")) {
		os.Exit(m.Run())
	}
	calls := 0
	code := IsolateMain(func() int {
		calls++
		if mode == "" {
			// A fixture launched with a cleared environment uses its cwd for
			// this probe. Check what the callback sees before Dispatch exits.
			data, err := os.ReadFile("expected-env")
			var want map[string]string
			if err != nil || json.Unmarshal(data, &want) != nil {
				return 81
			}
			for key, value := range want {
				if got, ok := os.LookupEnv(key); !ok || got != value {
					fmt.Fprintf(os.Stderr, "fixture %s=%q, want %q", key, got, value)
					return 82
				}
			}
		}
		fakecmd.Dispatch()
		process.RejectReexec("serve")
		if len(os.Args) == 2 && os.Args[1] == "local" {
			return 23
		}
		if mode == "setup-error" {
			fmt.Fprintln(os.Stderr, "unexpected callback")
			return 91
		}
		if mode == "borrow" && os.Getenv("PROJECT_ROOT") != "" {
			return 92
		}
		if err := os.Setenv("PROJECT_ROOT", os.Getenv("GIT_CEILING_DIRECTORIES")); err != nil {
			return 93
		}
		for _, key := range []string{"CONFIG_ONE", "CONFIG_TWO"} {
			dir := filepath.Join(os.Getenv("HOME"), key)
			if err := os.MkdirAll(dir, 0700); err != nil {
				return 94
			}
			if err := os.Setenv(key, dir); err != nil {
				return 95
			}
		}
		if len(os.Args) != 3 || os.Args[2] != "-test.v" {
			return 96
		}
		switch os.Args[1] {
		case "-test.run=^(" + strings.Join(suiteBodies, "|") + ")$", "-test.run=^(TestBorrowedBody)$", "-test.run=^(TestSocketBody)$", "-test.run=^(TestHeldBody)$":
			code := m.Run()
			if code == 0 && mode == "nonzero" {
				return 37
			}
			return code
		}
		return 97
	})
	if calls > 1 || code == 0 && calls != 1 {
		os.Exit(98)
	}
	os.Exit(code)
}

func fixtureEnv(overrides map[string]string) []string {
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, ok := overrides[key]; !ok {
			env = append(env, entry)
		}
	}
	for k, v := range overrides {
		env = append(env, k+"="+v)
	}
	return env
}

func checkGitBoundary(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "rev-parse", "--show-toplevel")
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "not a git repository") {
		t.Fatalf("discovery from %s: %q %v", dir, out, err)
	}
}

// TestBorrowedBody runs in a child that borrows the isolation of the suite
// that started it.
func TestBorrowedBody(t *testing.T) {
	if os.Getenv("SUITE_PROBE") != "borrow" {
		t.Skip("child process")
	}
	for _, k := range []string{"HOME", "GOTMPDIR", "TMPDIR", "GIT_CEILING_DIRECTORIES", "GIT_CONFIG_NOSYSTEM"} {
		if got, want := os.Getenv(k), os.Getenv("WANT_"+k); got != want {
			t.Errorf("%s=%q, want %q", k, got, want)
		}
	}
	if got, want := os.Getenv("PROJECT_ROOT"), os.Getenv("WANT_GIT_CEILING_DIRECTORIES"); got != want {
		t.Errorf("callback set PROJECT_ROOT=%q, want %q", got, want)
	}
	if root := isolation.SuiteRoot(); root != "" {
		t.Errorf("borrowing child owns suite root %q", root)
	}
	// Without a suite root a launcher is written for its fixture alone
	// instead of being linked to a shared file in the root.
	info, err := os.Stat(fakecmd.New(t, fakecmd.Reply{}).Path())
	if err != nil {
		t.Fatal(err)
	}
	if links := info.Sys().(*syscall.Stat_t).Nlink; links != 1 {
		t.Errorf("launcher has %d links, want 1", links)
	}
	checkGitBoundary(t, os.TempDir())
}

// borrow runs TestBorrowedBody in a child with the current isolation and a
// temporary directory of its own. git sets Git variables in the child; the
// child must keep them instead of the inherited isolation's.
func borrow(t *testing.T, git map[string]string) {
	t.Helper()
	childTemp := t.TempDir()
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") && !strings.HasPrefix(entry, "PROJECT_ROOT=") {
			env = append(env, entry)
		}
	}
	env = append(env, "SUITE_PROBE=borrow", "TMPDIR="+childTemp, "WANT_TMPDIR="+childTemp)
	for _, k := range []string{"HOME", "GOTMPDIR", "GIT_CEILING_DIRECTORIES", "GIT_CONFIG_NOSYSTEM"} {
		want := os.Getenv(k)
		if value, ok := git[k]; ok {
			env = append(env, k+"="+value)
			want = value
		}
		env = append(env, "WANT_"+k+"="+want)
	}
	marker := filepath.Join(os.Getenv("HOME"), "still-owned")
	if err := os.WriteFile(marker, []byte("owner"), 0600); err != nil {
		t.Fatal(err)
	}
	testsupport.RunTests(t, env, "TestBorrowedBody").Require(t, 0, testsupport.Pass)
	if b, err := os.ReadFile(marker); err != nil || string(b) != "owner" {
		t.Fatalf("parent marker %s after borrow: %q, %v; want %q", marker, b, err, "owner")
	}
}

// suiteBodies run together in one child that owns the isolation, started by
// TestSuiteOwnerRestoresAndRemovesOnlyItsRoot with the caller's directory in
// PROBE_BASE.
var suiteBodies = []string{
	"TestSuiteRootBody",
	"TestSuiteHomeBody",
	"TestSuiteGitBody",
	"TestSuiteGoEnvironmentBody",
	"TestSuiteBorrowBody",
	"TestSuiteNestedIsolateBody",
	"TestSuiteParallelTempDirsBody",
	"TestSuiteReexecBody",
	"TestSuiteFixtureLaunchBody",
	"TestSuiteReadOnlyCacheBody",
}

// suiteChild skips the test outside a suite child and returns the caller's
// temporary directory.
func suiteChild(t *testing.T) string {
	t.Helper()
	switch os.Getenv("SUITE_PROBE") {
	case "before", "nonzero":
	default:
		t.Skip("child process")
	}
	return os.Getenv("PROBE_BASE")
}

func TestSuiteRootBody(t *testing.T) {
	base := suiteChild(t)
	root := os.TempDir()
	if parent, name := filepath.Dir(root), filepath.Base(root); parent != base || len(name) != 1 {
		t.Errorf("root %q, want a one-character name in %q", root, base)
	}
	if got := os.Getenv("GOTMPDIR"); got != root {
		t.Errorf("GOTMPDIR=%q, want %q", got, root)
	}
	if got := os.Getenv("GIT_CEILING_DIRECTORIES"); got != base {
		t.Errorf("GIT_CEILING_DIRECTORIES=%q, want %q", got, base)
	}
	info, err := os.Stat(root)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0700 {
		t.Errorf("root %q has mode %v, want %v", root, mode, os.FileMode(0700))
	}
	// The parent checks that the owner removes this root.
	if err := os.WriteFile(filepath.Join(base, "root"), []byte(root), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSuiteHomeBody(t *testing.T) {
	suiteChild(t)
	home, err := os.UserHomeDir()
	if want := filepath.Join(os.TempDir(), "home"); err != nil || home != want {
		t.Fatalf("home %q, %v; want %q", home, err, want)
	}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "CONFIG_ONE", "CONFIG_TWO"} {
		dir := os.Getenv(key)
		if dir != home && !strings.HasPrefix(dir, home+"/") {
			t.Errorf("%s=%q, want %q or a directory in it", key, dir, home)
			continue
		}
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Errorf("%s=%q is not a directory: %v", key, dir, err)
			continue
		}
		if _, err := os.Stat(filepath.Join(dir, "outside")); !os.IsNotExist(err) {
			t.Errorf("caller's file visible in %s=%q: %v", key, dir, err)
		}
	}
}

func TestSuiteGitBody(t *testing.T) {
	suiteChild(t)
	if got, ok := os.LookupEnv("GIT_DIR"); ok && got != "" {
		t.Errorf("GIT_DIR=%q leaked from the caller", got)
	}
	if got := os.Getenv("GIT_CONFIG_NOSYSTEM"); got != "1" {
		t.Errorf("GIT_CONFIG_NOSYSTEM=%q, want 1", got)
	}
	root := os.TempDir()
	checkGitBoundary(t, root)
	dir := t.TempDir()
	if !strings.HasPrefix(dir, root+"/") {
		t.Fatalf("t.TempDir %q outside root %q", dir, root)
	}
	checkGitBoundary(t, dir)
}

func TestSuiteGoEnvironmentBody(t *testing.T) {
	base := suiteChild(t)
	// GOENV names a file in the caller's directory that sets GOMODCACHE.
	if got, want := os.Getenv("GOMODCACHE"), filepath.Join(base, "modules"); got != want {
		t.Errorf("GOMODCACHE=%q, want %q", got, want)
	}
	if got, want := os.Getenv("GOPATH"), filepath.Join(base, "gopath"); got != want {
		t.Errorf("GOPATH=%q, want %q", got, want)
	}
	out, err := exec.Command("go", "env", "GOTELEMETRY").Output()
	if got := strings.TrimSpace(string(out)); err != nil || got != "off" {
		t.Errorf("GOTELEMETRY=%q, %v; want off", got, err)
	}
}

func TestSuiteBorrowBody(t *testing.T) {
	suiteChild(t)
	borrow(t, nil)
	// A child that sets its own Git settings keeps them.
	borrow(t, map[string]string{
		"GIT_CEILING_DIRECTORIES": os.Getenv("GIT_CEILING_DIRECTORIES") + string(os.PathListSeparator) + os.Getenv("HOME"),
		"GIT_CONFIG_NOSYSTEM":     "0",
	})
}

func TestSuiteNestedIsolateBody(t *testing.T) {
	base := suiteChild(t)
	root, home := os.TempDir(), os.Getenv("HOME")
	var inner string
	t.Run("serial", func(t *testing.T) {
		inner = Isolate(t)
		if !strings.HasPrefix(inner, root+"/") {
			t.Errorf("inner root %q outside suite root %q", inner, root)
		}
		for key, want := range map[string]string{
			"HOME":                    filepath.Join(inner, "home"),
			"GIT_CEILING_DIRECTORIES": filepath.Dir(inner),
			"TMPDIR":                  inner,
		} {
			if got := os.Getenv(key); got != want {
				t.Errorf("in nested isolation %s=%q, want %q", key, got, want)
			}
		}
		borrow(t, nil)
	})
	if _, err := os.Stat(inner); !os.IsNotExist(err) {
		t.Errorf("inner root %q after cleanup: %v", inner, err)
	}
	for key, want := range map[string]string{"HOME": home, "GIT_CEILING_DIRECTORIES": base, "TMPDIR": root} {
		if got := os.Getenv(key); got != want {
			t.Errorf("after nested isolation %s=%q, want %q", key, got, want)
		}
	}
	borrow(t, nil)
}

func TestSuiteParallelTempDirsBody(t *testing.T) {
	suiteChild(t)
	root, home := os.TempDir(), os.Getenv("HOME")
	var dirs [2]string
	t.Run("siblings", func(t *testing.T) {
		for i := range dirs {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				dirs[i] = t.TempDir()
				if got := os.Getenv("HOME"); got != home {
					t.Errorf("HOME=%q, want %q", got, home)
				}
				if got := os.TempDir(); got != root {
					t.Errorf("os.TempDir()=%q, want %q", got, root)
				}
			})
		}
	})
	if dirs[0] == dirs[1] {
		t.Fatalf("parallel subtests share t.TempDir %q", dirs[0])
	}
}

func TestSuiteReexecBody(t *testing.T) {
	suiteChild(t)
	for _, test := range []struct {
		arg  string
		code int
	}{{"local", 23}, {"serve", 1}} {
		child := testsupport.Run(t, nil, test.arg)
		if child.ExitCode != test.code || test.arg == "serve" && !strings.Contains(child.Output, "refuses") {
			t.Errorf("%s: exit code %d, want %d: %q", test.arg, child.ExitCode, test.code, child.Output)
		}
	}
}

func TestSuiteFixtureLaunchBody(t *testing.T) {
	suiteChild(t)
	dir := t.TempDir()
	f := fakecmd.New(t, fakecmd.Reply{Stdout: []byte("yes"), ExitCode: 23})
	for i, launch := range []struct {
		name string
		env  []string
	}{
		{"inherited environment", os.Environ()},
		{"empty environment", []string{}},
		{"own HOME and empty XDG_CONFIG_HOME", []string{"HOME=" + dir, "XDG_CONFIG_HOME="}},
	} {
		want := make(map[string]string)
		for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "TMPDIR", "GOTMPDIR", "GIT_CONFIG_NOSYSTEM", "GIT_CEILING_DIRECTORIES", "GOENV", "GOPATH", "GOMODCACHE", "GOCACHE"} {
			want[key] = os.Getenv(key)
		}
		if i == 2 {
			want["HOME"] = dir
			want["XDG_CONFIG_HOME"] = ""
		}
		data, err := json.Marshal(want)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "expected-env"), data, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), f.Path(), "serve")
		cmd.Env = launch.env
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 23 || string(out) != "yes" {
			t.Fatalf("fixture launch with %s: %q, %v; want exit status 23 and %q", launch.name, out, err, "yes")
		}
		if calls := len(f.Calls()); calls != i+1 {
			t.Fatalf("fixture launch with %s: %d calls recorded, want %d", launch.name, calls, i+1)
		}
	}
}

// TestSuiteReadOnlyCacheBody leaves a read-only module cache with a link to
// the caller's directory for the owner to remove.
func TestSuiteReadOnlyCacheBody(t *testing.T) {
	base := suiteChild(t)
	cache := filepath.Join(os.Getenv("HOME"), "go", "pkg", "mod", "fixture", "module")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "go.mod"), nil, 0444); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "outside"), filepath.Join(cache, "link")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{cache, filepath.Dir(cache)} {
		if err := os.Chmod(dir, 0555); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSuiteOwnerRestoresAndRemovesOnlyItsRoot(t *testing.T) {
	parent := testsupport.PhysicalPath(t, t.TempDir())
	// Paths of the owner reach shell scripts and Git; the name needs quoting.
	base := filepath.Join(parent, "it's a $dir")
	if err := os.Mkdir(base, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q", base)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + base, "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git init %q: %v: %s", base, err, out)
	}
	outside := filepath.Join(base, "outside")
	if err := os.WriteFile(outside, []byte("protected"), 0444); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(base, "goenv")
	if err := os.WriteFile(conf, []byte("GOMODCACHE="+filepath.Join(base, "modules")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		mode string
		code int
	}{{"before", 0}, {"nonzero", 37}} {
		t.Run(tc.mode, func(t *testing.T) {
			env := fixtureEnv(map[string]string{
				"SUITE_PROBE":     tc.mode,
				"PROBE_BASE":      base,
				"TMPDIR":          base,
				"HOME":            base,
				"XDG_CONFIG_HOME": base,
				"XDG_CACHE_HOME":  base,
				"XDG_DATA_HOME":   base,
				"XDG_STATE_HOME":  base,
				"GOENV":           conf,
				"GOPATH":          filepath.Join(base, "gopath"),
				"GOMODCACHE":      "",
				"GIT_DIR":         base,
				"CONFIG_ONE":      base,
				"CONFIG_TWO":      base,
				"LC_ALL":          "C",
			})
			testsupport.RunTests(t, env, suiteBodies...).Require(t, tc.code, testsupport.Pass)
			root, err := os.ReadFile(filepath.Join(base, "root"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(string(root)); !os.IsNotExist(err) {
				t.Errorf("owner root %q after the suite: %v", root, err)
			}
			data, err := os.ReadFile(outside)
			if err != nil || string(data) != "protected" {
				t.Errorf("caller's file %q: %q, %v; want %q", outside, data, err, "protected")
			}
			info, err := os.Stat(outside)
			if err != nil {
				t.Fatal(err)
			}
			if mode := info.Mode().Perm(); mode != 0444 {
				t.Errorf("caller's file %q has mode %v, want %v", outside, mode, os.FileMode(0444))
			}
		})
	}
}

func TestSuiteRootIsInThePhysicalTemporaryDirectory(t *testing.T) {
	for _, tc := range []struct {
		name             string
		tmpdir, gotmpdir string // "link" is a symlink to "physical"
	}{
		{"symlinked TMPDIR before GOTMPDIR", "link", "other"},
		{"symlinked GOTMPDIR without TMPDIR", "", "link"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parent := testsupport.PhysicalPath(t, t.TempDir())
			dirs := map[string]string{"": ""}
			for _, name := range []string{"physical", "other"} {
				dirs[name] = filepath.Join(parent, name)
				if err := os.Mkdir(dirs[name], 0700); err != nil {
					t.Fatal(err)
				}
			}
			dirs["link"] = filepath.Join(parent, "link")
			if err := os.Symlink(dirs["physical"], dirs["link"]); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TMPDIR", dirs[tc.tmpdir])
			t.Setenv("GOTMPDIR", dirs[tc.gotmpdir])
			var root, ceiling string
			if code := IsolateMain(func() int {
				root, ceiling = os.TempDir(), os.Getenv("GIT_CEILING_DIRECTORIES")
				return 0
			}); code != 0 {
				t.Fatalf("IsolateMain returned %d", code)
			}
			want := dirs["physical"]
			if filepath.Dir(root) != want {
				t.Errorf("suite root %q, want a directory in %q", root, want)
			}
			if ceiling != want {
				t.Errorf("GIT_CEILING_DIRECTORIES=%q, want %q", ceiling, want)
			}
		})
	}
}

func TestSuiteRollsBackPartialSetup(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Setenv("GIT_DIR", "")
	// Setup reads no Go environment, so it reaches the telemetry command,
	// which cannot start.
	goenv := t.TempDir()
	for _, key := range []string{"GOENV", "GOPATH", "GOMODCACHE", "GOCACHE"} {
		t.Setenv(key, filepath.Join(goenv, key))
	}
	t.Setenv("PATH", base)
	before := os.Environ()
	stderr, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	// No other test runs while this serial test does.
	saved := os.Stderr
	os.Stderr = stderr
	code := func() int {
		defer func() { os.Stderr = saved }()
		return IsolateMain(func() int { t.Fatal("unexpected run"); return 0 })
	}()
	if code != 1 {
		t.Fatal(code)
	}
	// Setup fails at its last command, after it changed HOME, TMPDIR and XDG_*.
	message, err := os.ReadFile(stderr.Name())
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Split(strings.TrimSuffix(string(message), "\n"), "\n"); len(lines) != 1 ||
		!strings.HasPrefix(lines[0], "testenv.IsolateMain: configure ") || !strings.Contains(lines[0], ": disable telemetry in test home: ") {
		t.Fatalf("setup failure %q, want one failure to disable telemetry", message)
	}
	after := os.Environ()
	slices.Sort(before)
	slices.Sort(after)
	if !slices.Equal(before, after) {
		t.Fatal("environment not restored")
	}
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
		t.Fatalf("partial setup: %v %v", entries, err)
	}
}

func TestSocketBody(t *testing.T) {
	if os.Getenv("SUITE_PROBE") != "socket" {
		t.Skip("child process")
	}
	path := filepath.Join(socket.Dir(t, "s"), "s")
	if len(path) != 103 {
		t.Fatalf("length %d", len(path))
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
}

func TestSocketAtPhysicalAddressLimit(t *testing.T) {
	// Leave enough space to choose the exact physical byte length. The
	// module's test suite requires a caller TMPDIR of at most 75 bytes.
	parent, err := os.MkdirTemp("", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(parent); err != nil {
			t.Error(err)
		}
	})
	parent = testsupport.PhysicalPath(t, parent)
	for _, baseLen := range []int{92, 93} {
		padding := baseLen - len(parent) - 1
		if padding < 1 {
			t.Fatalf("shorten TMPDIR to run socket tests: fixture parent is %d bytes", len(parent))
		}
		base := filepath.Join(parent, strings.Repeat("d", padding))
		if err := os.Mkdir(base, 0700); err != nil {
			t.Fatal(err)
		}
		child := testsupport.RunTests(t, fixtureEnv(map[string]string{"SUITE_PROBE": "socket", "TMPDIR": base}), "TestSocketBody")
		if baseLen == 92 {
			child.Require(t, 0, testsupport.Pass)
		} else {
			child.Require(t, 1, testsupport.Fail)
			if !strings.Contains(child.Output, "needs 104 bytes") || !strings.Contains(child.Output, "by 1 bytes") {
				t.Fatalf("over limit: %q", child.Output)
			}
		}
		if entries, err := os.ReadDir(base); err != nil || len(entries) != 0 {
			t.Fatalf("left %v: %v", entries, err)
		}
	}
}

func TestHeldBody(t *testing.T) {
	if os.Getenv("SUITE_PROBE") != "hold" {
		t.Skip("child process")
	}
	fmt.Fprintln(os.Stdout, os.TempDir())
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentSuitesRespectOccupiedNames(t *testing.T) {
	base := testsupport.PhysicalPath(t, t.TempDir())
	file := filepath.Join(base, "a")
	if err := os.WriteFile(file, []byte("keep"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, filepath.Join(base, "b")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(base, "c"), 0700); err != nil {
		t.Fatal(err)
	}
	hold := func() (root string, release func()) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		cmd := testsupport.TestCommand(ctx, "TestHeldBody")
		cmd.Env = testsupport.Env(fixtureEnv(map[string]string{"SUITE_PROBE": "hold", "TMPDIR": base}))
		cmd.Stderr = os.Stderr
		in, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		release = sync.OnceFunc(func() {
			defer cancel()
			in.Close()
			if err := cmd.Wait(); err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(release)
		// The verbose child announces the test before the body prints its root.
		lines := bufio.NewReader(out)
		line, err := lines.ReadString('\n')
		for err == nil && strings.HasPrefix(line, "=== ") {
			line, err = lines.ReadString('\n')
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSuffix(line, "\n"), release
	}
	one, releaseOne := hold()
	two, releaseTwo := hold()
	if one != filepath.Join(base, "d") || two != filepath.Join(base, "e") {
		t.Fatalf("roots %q %q", one, two)
	}
	releaseOne()
	releaseTwo()
	for _, c := range "defghijklmnopqrstuvwxyz0123456789" {
		if err := os.Mkdir(filepath.Join(base, string(c)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	longer, release := hold()
	if longer != filepath.Join(base, "aa") {
		t.Fatal(longer)
	}
	release()
	if entries, err := os.ReadDir(base); err != nil || len(entries) != 36 {
		t.Fatalf("entries: %v %v", entries, err)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != "keep" {
		t.Fatalf("reserved file: %q %v", b, err)
	}
	if dst, err := os.Readlink(filepath.Join(base, "b")); err != nil || dst != file {
		t.Fatalf("reserved symlink: %q %v", dst, err)
	}
}

func TestInvalidIsolationNeverClaimsForeignDirectory(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ key, value, want string }{
		{isolation.Marker, "", "invalid inherited isolation"},
		{isolation.Marker, "stale:" + dir, "invalid inherited isolation"},
		{"TMPDIR", filepath.Join(dir, "a:b"), "cannot represent Git discovery ceiling"},
		{"PATH", dir, "configure "},
	} {
		if tc.key == "TMPDIR" {
			if err := os.Mkdir(tc.value, 0700); err != nil {
				t.Fatal(err)
			}
		}
		env := map[string]string{"SUITE_PROBE": "setup-error", "TMPDIR": dir}
		env[tc.key] = tc.value
		child := testsupport.Run(t, fixtureEnv(env), "probe")
		if child.ExitCode != 1 || !strings.Contains(child.Output, "testenv.IsolateMain:") || !strings.Contains(child.Output, tc.want) || strings.Contains(child.Output, "unexpected callback") {
			t.Fatalf("setup failure: exit code %d: %q", child.ExitCode, child.Output)
		}
		if _, err := os.Stat(dir); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPreviousTokenCannotBorrowReusedRoot(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	var previousMarker, previousRoot string
	if code := IsolateMain(func() int {
		previousMarker = os.Getenv(isolation.Marker)
		previousRoot = os.TempDir()
		return 0
	}); code != 0 {
		t.Fatalf("first owner returned %d", code)
	}
	code := IsolateMain(func() int {
		if root := os.TempDir(); root != previousRoot {
			t.Fatalf("second root %q, want %q", root, previousRoot)
		}
		child := testsupport.Run(t, fixtureEnv(map[string]string{"SUITE_PROBE": "setup-error", isolation.Marker: previousMarker}), "probe")
		if child.ExitCode != 1 || !strings.Contains(child.Output, "invalid inherited isolation: marker mismatch") {
			t.Fatalf("borrow with previous token: exit code %d: %s", child.ExitCode, child.Output)
		}
		if _, err := os.Stat(os.Getenv("HOME")); err != nil {
			t.Fatalf("owner's home after rejected borrow: %v", err)
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("second owner returned %d", code)
	}
}

func TestPanicRestoresOwnedEnvironment(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("GIT_AUTHOR_NAME", "")
	before := os.Environ()
	var root string
	func() {
		defer func() {
			if r := recover(); r != "fixture panic" {
				t.Fatalf("panic %v", r)
			}
		}()
		IsolateMain(func() int { root = os.TempDir(); panic("fixture panic") })
	}()
	after := os.Environ()
	slices.Sort(before)
	slices.Sort(after)
	if !slices.Equal(before, after) {
		t.Fatal("environment not restored")
	}
	if _, err := os.Stat(root); root == "" || !os.IsNotExist(err) {
		t.Fatalf("panic root %q: %v", root, err)
	}
}

func TestCleanupErrorPreservesFirstFailure(t *testing.T) {
	for _, tc := range []struct{ run, want int }{{0, 1}, {37, 37}} {
		t.Run(strconv.Itoa(tc.run), func(t *testing.T) {
			t.Setenv("TMPDIR", t.TempDir())
			var path string
			code := IsolateMain(func() int {
				path = filepath.Join(os.TempDir(), "immutable")
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("chflags", "uchg", path).CombinedOutput(); err != nil {
					t.Fatalf("set immutable flag: %v: %s", err, out)
				}
				t.Cleanup(func() {
					if out, err := exec.Command("chflags", "nouchg", path).CombinedOutput(); err != nil {
						t.Errorf("clear immutable flag: %v: %s", err, out)
					}
				})
				return tc.run
			})
			if _, err := os.Stat(path); err != nil {
				t.Fatalf("expected cleanup to leave the immutable file: %v", err)
			}
			if code != tc.want {
				t.Errorf("IsolateMain returned %d after run returned %d, want %d", code, tc.run, tc.want)
			}
		})
	}
}
