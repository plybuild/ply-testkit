package testenv

import (
	"bufio"
	"bytes"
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
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/fakecmd"
	"github.com/plybuild/ply-testkit/internal/isolation"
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
		if len(os.Args) != 2 {
			return 96
		}
		switch os.Args[1] {
		case "-test.run=^TestSuiteBody$", "-test.run=^TestBorrowedBody$", "-test.run=^TestSocketBody$", "-test.run=^TestHeldBody$":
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

func TestBorrowedBody(t *testing.T) {
	if os.Getenv("SUITE_PROBE") != "borrow" {
		t.Skip("child process")
	}
	for _, k := range []string{"HOME", "GOTMPDIR", "TMPDIR", "GIT_CEILING_DIRECTORIES"} {
		if got, want := os.Getenv(k), os.Getenv("WANT_"+k); got != want {
			t.Errorf("%s=%q, want %q", k, got, want)
		}
	}
	if os.Getenv("PROJECT_ROOT") != os.Getenv("WANT_GIT_CEILING_DIRECTORIES") || os.Getenv("GIT_CONFIG_NOSYSTEM") != "1" {
		t.Fatal("missing callback or Git settings")
	}
	checkGitBoundary(t, os.TempDir())
}

func borrow(t *testing.T) {
	t.Helper()
	childTemp := t.TempDir()
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GIT_") && !strings.HasPrefix(entry, "PROJECT_ROOT=") {
			env = append(env, entry)
		}
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestBorrowedBody$")
	cmd.Env = append(env, "SUITE_PROBE=borrow", "TMPDIR="+childTemp, "WANT_TMPDIR="+childTemp)
	for _, k := range []string{"HOME", "GOTMPDIR", "GIT_CEILING_DIRECTORIES"} {
		cmd.Env = append(cmd.Env, "WANT_"+k+"="+os.Getenv(k))
	}
	marker := filepath.Join(os.Getenv("HOME"), "still-owned")
	if err := os.WriteFile(marker, []byte("owner"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("borrow: %v %s", err, out)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "owner" {
		t.Fatalf("lost parent marker: %q %v", b, err)
	}
}

func TestSuiteBody(t *testing.T) {
	switch os.Getenv("SUITE_PROBE") {
	case "before", "nonzero":
	default:
		t.Skip("child process")
	}
	base := os.Getenv("PROBE_BASE")
	root := os.TempDir()
	if filepath.Dir(root) != base || len(filepath.Base(root)) != 1 || os.Getenv("GOTMPDIR") != root || os.Getenv("GIT_CEILING_DIRECTORIES") != base {
		t.Fatalf("root %q, env %s %s", root, os.Getenv("GOTMPDIR"), os.Getenv("GIT_CEILING_DIRECTORIES"))
	}
	home, err := os.UserHomeDir()
	if err != nil || home != filepath.Join(root, "home") {
		t.Fatalf("home %q %v", home, err)
	}
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "CONFIG_ONE", "CONFIG_TWO"} {
		dir := os.Getenv(key)
		if dir != home && !strings.HasPrefix(dir, home+"/") {
			t.Fatalf("%s=%s", key, dir)
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			t.Fatalf("%s: %v", dir, err)
		}
		if _, err := os.Stat(filepath.Join(dir, "outside")); !os.IsNotExist(err) {
			t.Fatalf("caller marker visible: %v", err)
		}
	}
	if os.Getenv("GIT_DIR") != "" || os.Getenv("GIT_CONFIG_NOSYSTEM") != "1" {
		t.Fatal("Git environment leaked")
	}
	if s := os.Getenv("GOMODCACHE"); s != filepath.Join(base, "modules") {
		t.Fatalf("GOMODCACHE=%s", s)
	}
	if s := os.Getenv("GOPATH"); s != filepath.Join(base, "gopath") {
		t.Fatalf("GOPATH=%s", s)
	}
	if out, err := exec.Command("go", "env", "GOTELEMETRY").Output(); err != nil || strings.TrimSpace(string(out)) != "off" {
		t.Fatalf("telemetry %q %v", out, err)
	}
	checkGitBoundary(t, root)
	dir := t.TempDir()
	if !strings.HasPrefix(dir, root+"/") {
		t.Fatalf("temp %s", dir)
	}
	checkGitBoundary(t, dir)
	borrow(t)
	var inner string
	t.Run("serial", func(t *testing.T) {
		inner = Isolate(t)
		if !strings.HasPrefix(inner, root+"/") || os.Getenv("HOME") != filepath.Join(inner, "home") || os.Getenv("GIT_CEILING_DIRECTORIES") != filepath.Dir(inner) || os.TempDir() != inner {
			t.Fatalf("inner root %s", inner)
		}
		borrow(t)
	})
	if _, err := os.Stat(inner); !os.IsNotExist(err) || os.TempDir() != root || os.Getenv("HOME") != home || os.Getenv("GIT_CEILING_DIRECTORIES") != base {
		t.Fatalf("after inner cleanup %v", err)
	}
	borrow(t)
	var dirs [2]string
	t.Run("siblings", func(t *testing.T) {
		for i := range dirs {
			t.Run(strconv.Itoa(i), func(t *testing.T) {
				t.Parallel()
				dirs[i] = t.TempDir()
				if os.Getenv("HOME") != home || os.TempDir() != root {
					t.Error("suite environment changed")
				}
			})
		}
	})
	if dirs[0] == dirs[1] {
		t.Fatal(dirs)
	}
	for _, test := range []struct {
		arg  string
		code int
	}{{"local", 23}, {"serve", 1}} {
		cmd := exec.CommandContext(t.Context(), os.Args[0], test.arg)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != test.code || test.arg == "serve" && !bytes.Contains(out, []byte("refuses")) {
			t.Fatalf("%s: %q %v", test.arg, out, err)
		}
	}
	f := fakecmd.New(t, fakecmd.Reply{Stdout: []byte("yes"), ExitCode: 23})
	for i, childEnv := range [][]string{os.Environ(), {}, {"HOME=" + dir, "XDG_CONFIG_HOME="}} {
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
		cmd.Env = childEnv
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 23 || string(out) != "yes" || len(f.Calls()) != i+1 {
			t.Fatalf("fixture launch %d: %q %v", i, out, err)
		}
	}
	cache := filepath.Join(home, "go", "pkg", "mod", "fixture", "module")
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
	if err := os.WriteFile(filepath.Join(base, "root"), []byte(root), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestSuiteOwnerRestoresAndRemovesOnlyItsRoot(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", "init", "-q", base)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + base, "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%q %v", out, err)
	}
	if err := os.WriteFile(filepath.Join(base, "outside"), []byte("protected"), 0444); err != nil {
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
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSuiteBody$")
		cmd.Env = fixtureEnv(map[string]string{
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
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
			t.Fatalf("owner %s: %q %v", tc.mode, out, err)
		}
		b, err := os.ReadFile(filepath.Join(base, "root"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(string(b)); !os.IsNotExist(err) {
			t.Fatalf("owner root %q: %v", b, err)
		}
		data, err := os.ReadFile(filepath.Join(base, "outside"))
		if err != nil || string(data) != "protected" {
			t.Fatalf("outside %q %v", data, err)
		}
		info, err := os.Stat(filepath.Join(base, "outside"))
		if err != nil || info.Mode().Perm() != 0444 {
			t.Fatal("outside mode changed")
		}
	}
}

func TestSuiteRollsBackPartialSetup(t *testing.T) {
	base := t.TempDir()
	t.Setenv("TMPDIR", base)
	t.Setenv("GIT_DIR", "")
	t.Setenv("PATH", base) // the telemetry command cannot start
	before := os.Environ()
	code := IsolateMain(func() int { t.Fatal("unexpected run"); return 0 })
	if code != 1 {
		t.Fatal(code)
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
	parent, err = filepath.EvalSymlinks(parent)
	if err != nil {
		t.Fatal(err)
	}
	for _, baseLen := range []int{92, 93} {
		padding := baseLen - len(parent) - 1
		if padding < 1 {
			t.Fatalf("shorten TMPDIR to run socket tests: fixture parent is %d bytes", len(parent))
		}
		base := filepath.Join(parent, strings.Repeat("d", padding))
		if err := os.Mkdir(base, 0700); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSocketBody$")
		cmd.Env = fixtureEnv(map[string]string{"SUITE_PROBE": "socket", "TMPDIR": base})
		out, err := cmd.CombinedOutput()
		if baseLen == 92 && err != nil {
			t.Fatalf("103-byte socket: %q %v", out, err)
		}
		if baseLen == 93 && (err == nil || !strings.Contains(string(out), "needs 104 bytes") || !strings.Contains(string(out), "by 1 bytes")) {
			t.Fatalf("over limit: %q %v", out, err)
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
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHeldBody$")
		cmd.Env = fixtureEnv(map[string]string{"SUITE_PROBE": "hold", "TMPDIR": base})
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
		line, err := bufio.NewReader(out).ReadString('\n')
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
		cmd := exec.CommandContext(t.Context(), os.Args[0], "probe")
		cmd.Env = fixtureEnv(env)
		out, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 1 || !strings.Contains(string(out), "testenv.IsolateMain:") || !strings.Contains(string(out), tc.want) || strings.Contains(string(out), "unexpected callback") {
			t.Fatalf("setup failure: %v %q", err, out)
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
		cmd := exec.CommandContext(t.Context(), os.Args[0], "probe")
		cmd.Env = fixtureEnv(map[string]string{"SUITE_PROBE": "setup-error", isolation.Marker: previousMarker})
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 || !bytes.Contains(out, []byte("invalid inherited isolation: marker mismatch")) {
			t.Fatalf("borrow with previous token: %v: %s", err, out)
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
