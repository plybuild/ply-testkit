package testenv

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plybuild/ply-testkit/internal/testsupport"
)

func TestIsolateUsesPhysicalPathsAndRestoresEnvironment(t *testing.T) {
	dir := testsupport.PhysicalPath(t, t.TempDir())
	init := exec.Command("git", "init", "-q", dir)
	init.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1"}
	if out, err := init.CombinedOutput(); err != nil {
		t.Fatalf("create enclosing repository: %v: %s", err, out)
	}
	link := filepath.Join(dir, "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	// Isolate creates its root in GOTMPDIR, which differs from TMPDIR.
	otherTemp := filepath.Join(dir, "tmp")
	if err := os.Mkdir(otherTemp, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOTMPDIR", link)
	t.Setenv("TMPDIR", otherTemp)
	t.Setenv("HOME", dir)
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(dir, "gitconfig"))
	t.Setenv("GIT_AUTHOR_NAME", "inherited")
	t.Setenv("GIT_COMMITTER_EMAIL", "inherited@example.test")
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		t.Setenv(key, dir)
	}
	// Explicit Go paths should survive isolation as supplied.
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		t.Setenv(key, dir)
	}
	t.Setenv("GOENV", "off")
	var root string
	t.Run("isolated", func(t *testing.T) {
		root = Isolate(t)
		for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
			if got := os.Getenv(key); got != dir {
				t.Errorf("%s=%q, want %q", key, got, dir)
			}
		}
		if got := os.Getenv("GOENV"); got != "off" {
			t.Errorf("GOENV=%q", got)
		}
		resolved, err := filepath.EvalSymlinks(root)
		if err != nil || root != resolved || !filepath.IsAbs(root) {
			t.Fatalf("root %q resolves to %q, %v", root, resolved, err)
		}
		if parent := filepath.Dir(root); parent != dir {
			t.Errorf("root %q is in %q, want the physical GOTMPDIR %q", root, parent, dir)
		}
		for _, key := range []string{"TMPDIR", "GOTMPDIR"} {
			if got := os.Getenv(key); got != root {
				t.Errorf("%s=%q, want %q", key, got, root)
			}
		}
		if got, want := os.Getenv("GIT_CEILING_DIRECTORIES"), filepath.Dir(root); got != want {
			t.Errorf("GIT_CEILING_DIRECTORIES=%q, want %q", got, want)
		}
		for _, key := range []string{"GIT_AUTHOR_NAME", "GIT_COMMITTER_EMAIL", "GIT_CONFIG_GLOBAL"} {
			if _, ok := os.LookupEnv(key); ok {
				t.Errorf("inherited %s", key)
			}
		}
		home, err := os.UserHomeDir()
		if err != nil || !strings.HasPrefix(home, root+string(os.PathSeparator)) {
			t.Fatalf("HOME=%q, %v", home, err)
		}
		for _, key := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
			got := os.Getenv(key)
			if !strings.HasPrefix(got, home+string(os.PathSeparator)) {
				t.Errorf("%s outside home: %q", key, got)
			}
		}
		if got := os.Getenv("GIT_CONFIG_NOSYSTEM"); got != "1" {
			t.Errorf("GIT_CONFIG_NOSYSTEM=%q", got)
		}
		for _, dir := range []string{root, t.TempDir()} {
			cmd := exec.Command("git", "rev-parse", "--show-toplevel")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "LC_ALL=C")
			out, err := cmd.CombinedOutput()
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || !strings.Contains(string(out), "not a git repository") {
				t.Errorf("git discovery from %q: %v: %s", dir, err, out)
			}
		}
	})
	for key, want := range map[string]string{"GIT_AUTHOR_NAME": "inherited", "HOME": dir, "GOTMPDIR": link, "TMPDIR": otherTemp} {
		if got := os.Getenv(key); got != want {
			t.Errorf("after Isolate %s=%q, want %q", key, got, want)
		}
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("isolated directory still present: %v", err)
	}
}

func TestIsolatePreservesEffectiveGoEnvironment(t *testing.T) {
	dir := testsupport.PhysicalPath(t, t.TempDir())
	t.Setenv("HOME", dir)
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("XDG_CACHE_HOME", dir)
	for _, key := range []string{"GOCACHE", "GOPATH", "GOENV", "GOMODCACHE"} {
		t.Setenv(key, "")
	}
	// This test owns the simulated caller's home as well as the isolated home.
	if out, err := exec.Command("go", "telemetry", "off").CombinedOutput(); err != nil {
		t.Fatalf("configure caller fixture: %v: %s", err, out)
	}
	// A user go env file can override defaults even with empty shell variables.
	cmd := exec.Command("go", "env", "GOENV")
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	config := strings.TrimSpace(string(b))
	if !strings.HasPrefix(config, dir+string(os.PathSeparator)) {
		t.Fatalf("go env fixture escaped test directory: %s", config)
	}
	if err := os.MkdirAll(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	keys := []string{"GOCACHE", "GOPATH", "GOENV", "GOMODCACHE"}
	goEnv := func() string {
		t.Helper()
		out, err := exec.Command("go", append([]string{"env"}, keys...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("go env: %v: %s", err, out)
		}
		return string(out)
	}
	for name, setting := range map[string]string{
		"module cache": "GOMODCACHE=" + filepath.Join(dir, "modules"),
		"path":         "GOPATH=" + filepath.Join(dir, "gopath"),
	} {
		if err := os.WriteFile(config, []byte(setting+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
		before := goEnv()
		t.Run(name, func(t *testing.T) {
			Isolate(t)
			mode, err := exec.Command("go", "env", "GOTELEMETRY").Output()
			if err != nil || strings.TrimSpace(string(mode)) != "off" {
				t.Errorf("isolated telemetry mode %q, %v", mode, err)
			}
			if got := goEnv(); got != before {
				t.Errorf("go env changed from %q to %q", before, got)
			}
			// Commands started with their own GOPATH keep the caller's caches.
			var pinned strings.Builder
			for _, key := range keys {
				pinned.WriteString(os.Getenv(key) + "\n")
			}
			if got := pinned.String(); got != before {
				t.Errorf("pinned environment %q, want %q", got, before)
			}
		})
	}
}

func TestIsolateWritesNothingInInheritedHome(t *testing.T) {
	caller := testsupport.PhysicalPath(t, t.TempDir())
	t.Setenv("HOME", caller)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(caller, ".config"))
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		t.Setenv(key, "")
		if err := os.Unsetenv(key); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("isolated", func(t *testing.T) {
		Isolate(t)
	})

	// Every Go command started during isolation has returned. A telemetry
	// sidecar started with the inherited home would have created its files
	// before the command that started it returned.
	err := filepath.WalkDir(caller, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if path != caller {
			t.Errorf("isolation wrote %s in the inherited home", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestIsolateIgnoresUnavailableInheritedToolchain(t *testing.T) {
	t.Setenv("GOTOOLCHAIN", "go1.27.97")
	t.Setenv("GOPROXY", "off")
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOENV"} {
		t.Setenv(key, "")
	}

	Isolate(t)
}

func TestIsolateRemovesReadOnlyDirectories(t *testing.T) {
	var root string
	t.Run("readonly", func(t *testing.T) {
		root = Isolate(t)
		locked := filepath.Join(root, "readonly")
		if err := os.Mkdir(locked, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(locked, "file"), nil, 0400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(locked, 0500); err != nil {
			t.Fatal(err)
		}

	})
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Errorf("cleanup left directory %s: %v", root, err)
	}
}
