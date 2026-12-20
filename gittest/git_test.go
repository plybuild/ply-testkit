package gittest

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/internal/testsupport"
	"github.com/plybuild/ply-testkit/testenv"
)

// enclosingRepository returns a repository with one commit that the caller's
// Git environment selects, and a symlink from outside it to an empty
// directory in its worktree.
func enclosingRepository(t *testing.T) (outer, link string) {
	t.Helper()
	outer = testsupport.PhysicalPath(t, t.TempDir())
	Init(t, outer, "main")
	Commit(t, outer, time.Time{}, "--allow-empty", "-m", "outer")
	inner := filepath.Join(outer, "inner repo")
	if err := os.Mkdir(inner, 0700); err != nil {
		t.Fatal(err)
	}
	link = filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(inner, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_DIR", filepath.Join(outer, ".git"))
	t.Setenv("GIT_WORK_TREE", outer)
	t.Setenv("GIT_INDEX_FILE", filepath.Join(outer, ".git", "index"))
	return outer, link
}

// repository returns a new repository with a file that is not yet added.
func repository(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	Init(t, dir, "main")
	if err := os.WriteFile(filepath.Join(dir, "two words"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestDiscoveryStopsBelowEnclosingRepository(t *testing.T) {
	_, link := enclosingRepository(t)
	if out, err := Command(t, link, "rev-parse", "--show-toplevel").CombinedOutput(); err == nil || !strings.Contains(string(out), "not a git repository") {
		t.Fatalf("discovery: %q %v", out, err)
	}
}

func TestCommandsLeaveEnclosingRepositoryUntouched(t *testing.T) {
	outer, link := enclosingRepository(t)
	head := Run(t, outer, "rev-parse", "HEAD")
	index := filepath.Join(outer, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	Init(t, link, "task")
	if err := os.WriteFile(filepath.Join(link, "two words"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	Run(t, link, "add", "-A")
	Commit(t, link, time.Time{}, "-m", "inner")
	if got := Run(t, outer, "rev-parse", "HEAD"); got != head {
		t.Fatalf("outer HEAD %s, want %s", got, head)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("outer index changed: %v", err)
	}
}

func TestCommandResolvesSymlinkedDirectory(t *testing.T) {
	_, link := enclosingRepository(t)
	Init(t, link, "task")
	physical, err := filepath.EvalSymlinks(link)
	if err != nil {
		t.Fatal(err)
	}
	if got := Run(t, link, "rev-parse", "--show-toplevel"); got != physical {
		t.Fatalf("root %q, want %q", got, physical)
	}
}

func TestInitCreatesNamedBranch(t *testing.T) {
	dir := t.TempDir()
	Init(t, dir, "task")
	if got := Run(t, dir, "symbolic-ref", "--short", "HEAD"); got != "task" {
		t.Fatalf("branch %q", got)
	}
}

func TestCallerConfigurationIsNotRead(t *testing.T) {
	home := t.TempDir()
	if err := os.Mkdir(filepath.Join(home, "git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{".gitconfig", "git/config"} {
		if err := os.WriteFile(filepath.Join(home, file), []byte("[fixture]\n poison = yes\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for k, v := range map[string]string{
		"HOME":               home,
		"XDG_CONFIG_HOME":    home,
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "fixture.poison",
		"GIT_CONFIG_VALUE_0": "yes",
	} {
		t.Setenv(k, v)
	}
	dir := repository(t)
	if out, err := Command(t, dir, "config", "--get", "fixture.poison").Output(); err == nil {
		t.Fatalf("read caller configuration: %q", out)
	}
}

func TestRepositoryConfigurationIsRead(t *testing.T) {
	dir := repository(t)
	Run(t, dir, "config", "fixture.local", "yes")
	if got := Run(t, dir, "config", "fixture.local"); got != "yes" {
		t.Fatal(got)
	}
}

func TestRepositoryAttributesApply(t *testing.T) {
	dir := repository(t)
	if err := os.WriteFile(filepath.Join(dir, ".gitattributes"), []byte("* fixture-attribute\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := Run(t, dir, "check-attr", "fixture-attribute", "two words"); got != "two words: fixture-attribute: set" {
		t.Fatal(got)
	}
}

func TestInitIgnoresCallerTemplate(t *testing.T) {
	template := t.TempDir()
	if err := os.WriteFile(filepath.Join(template, "from-caller"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_TEMPLATE_DIR", template)
	dir := t.TempDir()
	Init(t, dir, "main")
	if _, err := os.Stat(filepath.Join(dir, ".git", "from-caller")); !os.IsNotExist(err) {
		t.Fatalf("inherited init template: %v", err)
	}
}

func TestInitUsesEmptyTemplate(t *testing.T) {
	dir := t.TempDir()
	Init(t, dir, "main")
	for _, name := range []string{"hooks", "info", "description"} {
		if _, err := os.Lstat(filepath.Join(dir, ".git", name)); !os.IsNotExist(err) {
			t.Errorf(".git/%s from a template: %v", name, err)
		}
	}
}

func TestPrivateHomeIsRemovedFromTemporaryDirectory(t *testing.T) {
	for _, tc := range []struct {
		name     string
		gotmpdir bool
	}{
		{"GOTMPDIR", true},
		{"TMPDIR without GOTMPDIR", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, tmp, gotmp := testsupport.PhysicalPath(t, t.TempDir()), testsupport.PhysicalPath(t, t.TempDir()), testsupport.PhysicalPath(t, t.TempDir())
			t.Setenv("TMPDIR", tmp)
			t.Setenv("GOTMPDIR", gotmp)
			want := gotmp
			if !tc.gotmpdir {
				want = tmp
				if err := os.Unsetenv("GOTMPDIR"); err != nil {
					t.Fatal(err)
				}
			}
			t.Run("command", func(t *testing.T) {
				var home string
				for _, entry := range Command(t, repo, "status").Env {
					if value, ok := strings.CutPrefix(entry, "HOME="); ok {
						home = value
					}
				}
				if filepath.Dir(home) != want {
					t.Fatalf("private home %q, want it in %s", home, want)
				}
				if info, err := os.Stat(home); err != nil || !info.IsDir() {
					t.Fatalf("private home %s: %v", home, err)
				}
			})
			for _, dir := range []string{tmp, gotmp} {
				if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
					t.Errorf("%s after the command's test: %v, %v", dir, entries, err)
				}
			}
		})
	}
}

func TestCommitIgnoresCallerIdentityEnvironment(t *testing.T) {
	t.Setenv("GIT_AUTHOR_NAME", "wrong")
	t.Setenv("GIT_COMMITTER_DATE", "invalid")
	dir := repository(t)
	Run(t, dir, "add", "-A")
	Commit(t, dir, time.Time{}, "-m", "first")
	if got := Run(t, dir, "show", "-s", "--format=%an|%cI"); strings.ReplaceAll(got, "+00:00", "Z") != "Test|2000-01-01T00:00:00Z" {
		t.Fatal(got)
	}
}

func TestCommandLeavesStandardOutputRaw(t *testing.T) {
	dir := repository(t)
	Run(t, dir, "add", "-A")
	out, err := Command(t, dir, "ls-files", "-z").Output()
	if err != nil || string(out) != "two words\x00" {
		t.Fatalf("raw stdout %q: %v", out, err)
	}
}

func TestRunReturnsTrimmedStandardOutputOnly(t *testing.T) {
	dir := repository(t)
	if got := Run(t, dir, "-c", "alias.streams=!echo warning >&2 && echo '  output  '", "streams"); got != "output" {
		t.Fatalf("stdout %q", got)
	}
}

func TestCallerEnvironmentAndDirectoryStayUnchanged(t *testing.T) {
	dir := t.TempDir()
	env := os.Environ()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	Init(t, dir, "main")
	Run(t, dir, "config", "fixture.local", "yes")
	Commit(t, dir, time.Time{}, "--allow-empty", "-m", "first")
	if now, err := os.Getwd(); err != nil || now != cwd || !reflect.DeepEqual(env, os.Environ()) {
		t.Fatal("caller environment or directory changed")
	}
}

func TestCommandUsesEnglishDiagnostics(t *testing.T) {
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	cmd := Command(t, t.TempDir(), "rev-parse", "--show-toplevel")
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "not a git repository") {
		t.Fatalf("Git diagnostic %q, error %v", out, err)
	}
	if !slices.Contains(cmd.Environ(), "LC_ALL=C") {
		t.Error("Git command did not select the C locale")
	}
}

func TestIndependentCommitHistories(t *testing.T) {
	var heads [2]string
	t.Run("fixtures", func(t *testing.T) {
		for i := range heads {
			t.Run(string(rune('a'+i)), func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				Init(t, dir, "task")
				Commit(t, dir, time.Time{}, "--allow-empty", "-m", "first")
				show := func() string { return Run(t, dir, "show", "-s", "--format=%an|%ae|%cn|%ce|%aI|%cI") }
				const who = "Test|test@example.invalid|Test|test@example.invalid|"
				if got := show(); strings.ReplaceAll(got, "+00:00", "Z") != who+"2000-01-01T00:00:00Z|2000-01-01T00:00:00Z" {
					t.Fatal(got)
				}
				at := time.Date(2020, 1, 2, 21, 30, 40, 123, time.FixedZone("offset", -5*3600))
				if err := os.WriteFile(filepath.Join(dir, "file"), []byte("content"), 0600); err != nil {
					t.Fatal(err)
				}
				Run(t, dir, "add", "file")
				heads[i] = Commit(t, dir, at, "-m", "second")
				expected := at.Format(time.RFC3339)
				if got := show(); got != who+expected+"|"+expected {
					t.Fatal(got)
				}
				at = at.Add(time.Hour)
				Commit(t, dir, at, "--amend", "--no-edit", "--date", at.Format(time.RFC3339))
				expected = at.Format(time.RFC3339)
				if got := show(); got != who+expected+"|"+expected {
					t.Fatal(got)
				}
			})
		}
	})
	if heads[0] != heads[1] || len(heads[0]) < 40 {
		t.Fatalf("heads %v", heads)
	}
}

func TestGitFailureDiagnostics(t *testing.T) {
	testenv.Isolate(t)
	dir := t.TempDir()
	Init(t, dir, "main")
	Commit(t, dir, time.Time{}, "--allow-empty", "-m", "first")
	for _, tc := range []struct {
		name  string
		call  func(testing.TB)
		parts []string
	}{
		{"run", func(tb testing.TB) { Run(tb, dir, "bad command") }, []string{"gittest.Run:", dir, "\"bad command\"", "not a git command"}},
		{"commit", func(tb testing.TB) { Commit(tb, dir, time.Time{}, "-m", "no changes") }, []string{"gittest.Commit:", dir, "nothing to commit"}},
		{"init", func(tb testing.TB) { Init(tb, t.TempDir(), "bad branch") }, []string{"gittest.Init:", "bad branch"}},
		{"private home", func(tb testing.TB) {
			missing := filepath.Join(dir, "missing")
			tb.Setenv("GOTMPDIR", missing)
			tb.Setenv("TMPDIR", missing)
			Command(tb, dir, "status")
		}, []string{"gittest.Command: create private home", "missing", "no such file"}},
		{"file", func(tb testing.TB) {
			file := filepath.Join(dir, "file")
			if err := os.WriteFile(file, nil, 0600); err != nil {
				tb.Fatal(err)
			}
			Command(tb, file, "status")
		}, []string{"gittest.Command: open", "file: not a directory"}},
		{"missing directory", func(tb testing.TB) {
			Command(tb, filepath.Join(dir, "missing"), "status")
		}, []string{"gittest.Command: resolve", "missing", "no such file"}},
		{"ceiling", func(tb testing.TB) {
			p := filepath.Join(dir, "a:b", "child")
			if err := os.MkdirAll(p, 0700); err != nil {
				tb.Fatal(err)
			}
			Command(tb, p, "status")
		}, []string{"gittest.Command: cannot represent Git discovery ceiling", "a:b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			message, failed := testsupport.CatchFatal(t, tc.call)
			if !failed {
				t.Fatal("expected Git helper to fail")
			}
			for _, part := range tc.parts {
				if !strings.Contains(message, part) {
					t.Errorf("missing %q in %q", part, message)
				}
			}
		})
	}
}
