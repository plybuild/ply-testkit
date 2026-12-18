package gittest

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/plybuild/ply-testkit/testenv"
)

func TestDiscoveryAndConfigurationStayInFixture(t *testing.T) {
	outer := t.TempDir()
	Init(t, outer, "main")
	head := Commit(t, outer, time.Time{}, "--allow-empty", "-m", "outer")
	index := filepath.Join(outer, ".git", "index")
	before, err := os.ReadFile(index)
	if err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(outer, "inner repo")
	if err := os.Mkdir(sub, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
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
		"GIT_DIR":            filepath.Join(outer, ".git"),
		"GIT_WORK_TREE":      outer,
		"GIT_INDEX_FILE":     index,
		"GIT_CONFIG_COUNT":   "1",
		"GIT_CONFIG_KEY_0":   "fixture.poison",
		"GIT_CONFIG_VALUE_0": "yes",
		"GIT_AUTHOR_NAME":    "wrong",
		"GIT_COMMITTER_DATE": "invalid",
		"GIT_TEMPLATE_DIR":   home,
	} {
		t.Setenv(k, v)
	}
	env := os.Environ()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if out, err := Command(t, link, "rev-parse", "--show-toplevel").CombinedOutput(); err == nil || !strings.Contains(string(out), "not a git repository") {
		t.Fatalf("discovery: %q %v", out, err)
	}
	Init(t, link, "task")
	physical, err := filepath.EvalSymlinks(sub)
	if err != nil {
		t.Fatal(err)
	}
	if got := Run(t, link, "rev-parse", "--show-toplevel"); got != physical {
		t.Fatalf("root %q", got)
	}
	if got := Run(t, link, "symbolic-ref", "--short", "HEAD"); got != "task" {
		t.Fatalf("branch %q", got)
	}
	if err := Command(t, link, "config", "--get", "fixture.poison").Run(); err == nil {
		t.Fatal("read caller config")
	}
	Run(t, link, "config", "fixture.local", "yes")
	if got := Run(t, link, "config", "fixture.local"); got != "yes" {
		t.Fatal(got)
	}
	if err := os.WriteFile(filepath.Join(sub, "two words"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	Run(t, link, "add", "-A")
	out, err := Command(t, link, "ls-files", "-z").Output()
	if err != nil || string(out) != "two words\x00" {
		t.Fatalf("raw stdout %q: %v", out, err)
	}
	Commit(t, link, time.Time{}, "-m", "inner")
	if _, err := os.Stat(filepath.Join(sub, ".git", "git", "config")); !os.IsNotExist(err) {
		t.Fatalf("inherited init template: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, ".gitattributes"), []byte("* fixture-attribute\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := Run(t, link, "check-attr", "fixture-attribute", "two words"); got != "two words: fixture-attribute: set" {
		t.Fatal(got)
	}
	if got := Run(t, link, "-c", "alias.streams=!echo warning >&2 && echo '  output  '", "streams"); got != "output" {
		t.Fatalf("stdout %q", got)
	}
	if got := Run(t, outer, "rev-parse", "HEAD"); got != head {
		t.Fatal(got)
	}
	after, err := os.ReadFile(index)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("outer index changed: %v", err)
	}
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

type failure struct {
	*testing.T
	message string
}

func (f *failure) Fatalf(format string, args ...any) {
	f.message = fmt.Sprintf(format, args...)
	f.SkipNow()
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
		{"ceiling", func(tb testing.TB) {
			p := filepath.Join(dir, "a:b", "child")
			if err := os.MkdirAll(p, 0700); err != nil {
				t.Fatal(err)
			}
			Command(tb, p, "status")
		}, []string{"gittest.Command: cannot represent Git discovery ceiling", "a:b"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := &failure{}
			t.Run("invoke", func(t *testing.T) {
				r.T = t
				tc.call(r)
				t.Error("expected Git helper to fail")
			})
			for _, part := range tc.parts {
				if !strings.Contains(r.message, part) {
					t.Errorf("missing %q in %q", part, r.message)
				}
			}
		})
	}
}
