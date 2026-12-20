package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/plybuild/ply-testkit/internal/testsupport"
	"github.com/plybuild/ply-testkit/testenv"
)

// A stand-in for the go command records each invocation in a separate file.
func TestRecipeRunsUncachedTestsAndReportsBothLoads(t *testing.T) {
	bin := testsupport.PhysicalPath(t, t.TempDir())
	const body = `#!/bin/sh
set -eu
if test "$1" = version; then echo "go version go-test os/arch"; exit 0; fi
test "$GOMAXPROCS" = 1
test "$1" = test
test "$2" = -count=1
test "$3" = "-run=two words"
echo call >> "$RUN_DIR/calls"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	runDir := testsupport.PhysicalPath(t, t.TempDir())
	t.Setenv("RUN_DIR", runDir)
	var out bytes.Buffer
	var started atomic.Int32
	spinner := func(stop <-chan struct{}) {
		started.Add(1)
		<-stop
	}
	if err := run([]string{"--", "-run=two words"}, &out, spinner); err != nil {
		t.Fatal(err)
	}
	if int(started.Load()) != max(1, runtime.NumCPU()/2) {
		t.Fatalf("%d spinners", started.Load())
	}
	calls, err := os.ReadFile(filepath.Join(runDir, "calls"))
	if err != nil || bytes.Count(calls, []byte("call\n")) != 120 {
		t.Fatalf("%d invocations: %v", bytes.Count(calls, []byte("call\n")), err)
	}
	for _, want := range []string{"120/120", fmt.Sprintf("spinners=%d", max(1, runtime.NumCPU()/2)), fmt.Sprintf("NumCPU=%d", runtime.NumCPU()), "go version go-test os/arch", `args=["-run=two words"]`, "duration=", "GOMAXPROCS=1", "workers=8", "load before", "load after"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("missing %q in %q", want, out.String())
		}
	}
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte("#!/bin/sh\nif test \"$1\" = version; then echo go-version; exit 0; fi\necho broken\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := run([]string{"--", "./..."}, &out, spinner); err == nil || !strings.Contains(out.String(), "load after") || !strings.Contains(out.String(), "broken") {
		t.Fatalf("failed run: %v\n%s", err, out.String())
	}
}

func TestLoadAverageReadsThreeIntervals(t *testing.T) {
	for _, s := range []string{"12:13 up 3 days, load averages: 3.5 2.5 1.5", "12:13 up 3 days, load average: 3.5, 2.5, 1.5"} {
		got, err := parseLoad(s)
		if err != nil || fmt.Sprint(got) != "[3.5 2.5 1.5]" {
			t.Fatalf("load %v: %v", got, err)
		}
	}
	if _, err := parseLoad("uptime unavailable"); err == nil {
		t.Fatal("accepted missing load")
	}
}

// A user module reaches ply-loadrun through a go.work that uses a local checkout
// of this module, with an empty module cache and no network.
func TestPlyLoadrunRunsFromLocalCheckoutOffline(t *testing.T) {
	checkout, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	root := testenv.Isolate(t)
	// A checkout path with a space must survive the go.work syntax.
	spaced := filepath.Join(root, "checkout space")
	if err := os.Symlink(checkout, spaced); err != nil {
		t.Fatal(err)
	}
	user := filepath.Join(root, "user")
	modcache := filepath.Join(root, "modcache")
	for _, dir := range []string{user, modcache} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		"go.mod":  "module example.com/user\n\ngo 1.26.0\n",
		"go.work": fmt.Sprintf("go 1.26.0\n\nuse (\n\t.\n\t%q\n)\n", spaced),
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(user, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("go", "run", "github.com/plybuild/ply-testkit/cmd/ply-loadrun")
	cmd.Dir = user
	// A closed proxy port turns any network attempt into a visible failure.
	cmd.Env = append(os.Environ(), "GOMODCACHE="+modcache, "GOPROXY=off", "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=", "GOFLAGS=",
		"HTTPS_PROXY=http://127.0.0.1:1", "HTTP_PROXY=http://127.0.0.1:1")
	out, err := cmd.CombinedOutput()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || !strings.Contains(string(out), "usage: ply-loadrun -- [go test arguments]") {
		t.Fatalf("expected the usage message from ply-loadrun: %v\n%s", err, out)
	}
}
